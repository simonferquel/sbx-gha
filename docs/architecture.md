# Architecture

This page describes how sbx-gha works. The components described here are implemented, except the
further failure handling that the [implementation status](#implementation-status) table lists as not started;
the table also says how far each component was exercised against the real services.

## Overview

sbx-gha is a single Go binary acting as a controller. A YAML configuration declares
runner **pools**. Each pool is one GitHub runner scale set (the name a workflow puts in
`runs-on`), mapped to one kit composition and a sandbox size, with a minimum and a
maximum number of runners. The controller long-polls GitHub for the number of jobs
assigned to each pool and creates or deletes sandboxes to match. It keeps no database.

## How a job gets a runner

1. A workflow says `runs-on: <pool name>`. GitHub assigns the job to the pool's scale set.
2. The controller's listener for that pool receives updated statistics and the announced
   jobs. It acquires every announced job, then computes the target runner count:
   `min(maxRunners, minRunners + assigned jobs)`. The assigned jobs include the running ones.
3. For each missing runner, the controller starts a goroutine, so the listener is never
   blocked by a slow sandbox creation. A limit shared by all pools
   (`controller.maxConcurrentCreates`) bounds the starts in flight. The goroutine:
   - asks GitHub for a just-in-time (JIT) runner config, a single-use registration,
     for a runner named `<pool>-<8 random hex digits>`;
   - creates a sandbox from the pool's kits, with its markers (labels on the cloud service), a display name
     `<pool>-<random>`, and, on the cloud service, a server-side timeout set to delete the sandbox, as a leak guard;
   - starts the runner process in the sandbox, passing the JIT config in the process
     environment only.
4. When a runner takes a job, the controller tells its sandbox once, so that the sandbox can
   restart its time limit, which counts from its creation: a warm runner that waited long
   would otherwise be killed in the middle of its job. The runner exits after the job. When the
   controller sees the process exit it starts a replacement if the target still calls for one, without waiting for the sandbox deletion,
   and deletes the sandbox. If the runner died before taking a job, the controller also
   removes its registration from GitHub. A runner whose job GitHub reports completed no longer
   counts as live, and a runner that exits before that report lowers the cached assigned job
   count by one until the next statistics arrive, so a finished job never causes a runner to
   be started and then removed.
5. A start that takes longer than ten minutes, or fails, removes the registration GitHub
   returned, forgets the runner and delays the next start of that pool: 1 second, doubling
   with each failed start, parallel failures included, up to 1 minute. A successful start
   resets the delay.
6. When jobs are cancelled and there are more runners than the target, the controller
   removes idle runners only, never those still starting or running a job. It removes the
   registration from GitHub first and deletes the sandbox only once GitHub accepts. If GitHub
   answers that the runner has a job, the runner is kept and treated as busy.

At start, the controller finds or creates the pool's scale set in the default runner group,
named after the pool, and updates its labels (the pool name followed by the pool's `labels`)
when they differ. It never deletes a scale set.

The JIT config is deliberately never passed through kits, sandbox environment or kit
arguments, because all of those are readable on the sandbox.

## Sandbox provisioner

`internal/provisioner` runs each runner in a Docker sandbox, through the
[sandbox SDK](https://github.com/docker/sandbox-sdk). It is the implementation of the scaler's
`Provisioner` and `Instance` interfaces. The sandboxes are the ones of the Docker cloud sandbox service,
or, when the configuration says `sandboxes.deployment: local`, the ones of the sandbox daemon of the
machine the controller runs on: the SDK offers both behind the same client, and one deployment serves all the pools
(see [local sandboxes](operations.md#local-sandboxes)).

- **Creation.** The sandbox is created from the pool's kits, in the order of the configuration with
  their arguments, and from the pool's size preset (the service default when the pool has none). Its
  display name is the runner name, and its labels are `sbx-gha-pool` (the pool name),
  `sbx-gha-runner` (the runner name) and `sbx-gha-installation`, an identifier of the GitHub target:
  the first 16 hexadecimal characters of the SHA-256 of the configured `github.url`, lower-cased and
  without a trailing slash. The local daemon refuses any label set by the caller (and reports it as a refused
  kit), so with the local deployment the sandbox carries no labels and these three values, the markers, are the
  environment variables `SBX_GHA_POOL`, `SBX_GHA_RUNNER` and `SBX_GHA_INSTALLATION` instead; every process of the
  sandbox, workflow jobs included, sees them, and none is secret. The creation carries an idempotency key derived from the
  runner name, so a retried request cannot create a second sandbox. The secrets that the account
  marks as default are not bound to the sandbox, because it runs workflow code.
- **Time limit.** On the cloud service, the sandbox has a time limit equal to the pool's `jobTimeout`, with the action
  delete when it expires. The local daemon has no sandbox time limit: the sandbox is created without one,
  and `JobStarted` renews nothing. When the runner takes a job, `JobStarted` restarts the limit to the full
  `jobTimeout` from that moment, and retries temporary errors (1 second, doubling to 30 seconds) until its
  context ends, because a lost request would let the sandbox be deleted in the middle of the job. The
  service does not report the deadline back.
- **Time limit enforced by the controller.** The provisioner keeps its own deadline for every runner:
  `jobTimeout` after the sandbox was requested, moved to `jobTimeout` after the call to `JobStarted`
  (whatever the outcome of the request to the service). `Wait` returns an error once the deadline has
  passed, whatever the checks of the process returned, and never sleeps past it; the pool then deletes
  the sandbox like after any end of the wait. The reason is an observation of December 2026: the
  service deletes an unpolled sandbox within seconds of its time limit, but a sandbox whose process
  was polled every 2 or 10 seconds was deleted late (a 60 second limit: after 125 seconds) or not at
  all within 6 minutes (a 120 second limit). The sandbox's own time limit remains the guard for
  sandboxes that no controller watches, such as after a controller crash, on the cloud service; with local
  sandboxes nothing guards those, and they stay until a controller adopts and deletes them. A `jobTimeout`
  of zero or less enforces no deadline.
- **Runner process.** The runner command (by default `/home/agent/actions-runner/run.sh` in
  `/home/agent/actions-runner`) is started as a process in the sandbox, tagged `sbx-gha-runner`, with
  the JIT config in the variable `ACTIONS_RUNNER_INPUT_JITCONFIG` of that process only. It is not in
  the sandbox environment, the kit arguments, the labels or the name, and it is replaced by
  `[REDACTED]` in the provisioner's logs and errors, and the API error messages of a refused process
  start are dropped. When the process cannot be started the sandbox is deleted.
- **Watching.** The process is checked every 10 seconds, with a random spread of 20%, which is
  6 requests per minute per runner, instead of the polling of the SDK (every second). The
  service allows 2500 requests per minute per account, and waiting is not the only cost: the SDK
  waits for the creation of a sandbox (about 5 seconds) and for its deletion (about 1 second) by
  polling an operation at the poll interval of its client, 1 second by default, so 10 creations in
  parallel cost about 600 requests per minute. The program that builds the client is expected to set a
  longer poll interval. Errors that are temporary (network failures, rate limiting, errors of the
  service) are retried at the same pace without end. The wait ends with success when the process exits,
  and logs the exit code, plus the last lines of the output when it is not zero. It ends with an error
  when the sandbox or the process is gone, or the sandbox is not running (the time limit deleted it, or it
  is being deleted), and after 5 checks in a row that failed with an error that is not expected to
  pass (refused credentials, an answer that cannot be decoded), because the state of the runner is then
  unknown. A streak of failures is logged at its first failure and then every tenth.
- **Deletion.** Deleting the sandbox succeeds when it does not exist anymore, so it can be repeated.
- **Finding runners again.** `Existing` lists the runner environments of a pool that an earlier controller
  left. The service has no prefix or label filter for sandboxes, and its list carries no labels, so the
  provisioner lists every sandbox of the account, keeps those whose display name is
  `<pool name>-<8 lowercase hex digits>`, refreshes each of them, and keeps only those that carry all three
  markers (labels, or the environment variables above with local sandboxes, whose other variables are ignored): `sbx-gha-pool` equal to the pool name, `sbx-gha-runner` equal to their own display name, and
  `sbx-gha-installation` equal to the one of this controller. The rule is the name pattern plus the three
  markers, and the name is only a pre-filter: the account holds sandboxes unrelated to sbx-gha, and
  other installations of sbx-gha, which may serve a pool of the same name for another GitHub
  target. Nothing else is ever returned, so nothing else is ever deleted. The caller can pass a function
  naming the runners to skip, which are left out before any request is made for them, so that a runner
  the pool already tracks costs nothing but the listing. For each remaining sandbox the provisioner also looks up the process tagged
  `sbx-gha-runner` and reports whether it is still running. A sandbox deleted between the listing and
  its refresh is skipped. When the listing itself fails, the error says so; when the examination of one
  sandbox fails, the others are still returned together with the error, and the failed one is left out,
  because its state is unknown. The instance of a found runner behaves like a started one, except that
  its time limit counts from the moment of the adoption, since the start of its job is unknown, but never from
  later than `jobTimeout` after the creation of its sandbox. A warm runner is replaced after `jobTimeout`, so a
  job starts at the latest then and may run for `jobTimeout`: the sandbox lives at most until `createdAt + 2 ×
  jobTimeout`, however often the controller restarts, and a sandbox already past that moment when it is adopted is
  reported over its time limit by its first wait and deleted at once. The bound does not hold for a job assigned
  while no controller ran, to a runner that had idled past `jobTimeout`: it can be cut before it has run for
  `jobTimeout`, where the cloud service would have deleted the sandbox at `createdAt + jobTimeout` anyway. The
  instance also never logs the output of the runner process, whose JIT config the provisioner does not have and so
  cannot redact. A sandbox without a runner process only supports deletion.

## State

There is no database. State is rebuilt from two sources: GitHub (the scale set and its
runners) and the sandboxes that carry the controller's markers (labels, or environment variables on local sandboxes). On shutdown the controller stops starting
runners and leaves the sandboxes, the runners and the scale set in place.

**Adoption at start.** For each pool, once its scale set exists and before its first message session
is opened, the controller finds the runner environments of the pool (see the provisioner's
listing above) and looks up each one's registration on GitHub by runner name. A runner whose process is
running and which is registered is adopted: the pool tracks it as an idle runner and watches
it like one it started, so it counts toward the target and the messages about its jobs apply to it. Adopting it as
idle is safe even when it is running a job, because removing an idle runner asks GitHub first and GitHub
refuses while the runner has a job, which marks the runner busy. Any other environment, one whose
process exited or is missing, or which is not registered, is deleted, and its registration is removed
when there is one. The lookup of a registration by name searches the whole repository or organization, not
the scale set, so a registration that reports another scale set than the pool's is left alone together
with its sandbox, with a warning. A registration that reports no scale set is taken for the pool's.

When the listing fails, the pool does not open its session: the attempt is retried with the supervisor's
backoff for as long as it fails, because starting runners before the existing ones are counted would start
too many. When the listing works but some runner cannot be examined, for example because its registration
lookup keeps failing, the attempt is retried as well, but only until the third attempt: that one logs
the runners it could not handle and lets the pool start, so that one runner never keeps a pool from
working. The orphan cleanup takes care of such runners. Adoption happens once per controller process.

**Orphan cleanup.** From the first successful adoption, and for as long as the controller runs, every
5 minutes (the first pass after a random delay of up to 5 minutes, also while the listener is restarting)
the controller lists the environments of the pool again. An environment that the pool does not track
and that was created more than 15 minutes ago is an orphan, for example a sandbox whose creation
response was lost, and is deleted together with its registration. The pool tracks every runner from
the moment its start is requested, and a start is given 10 minutes, so a younger sandbox may belong to a
start in flight and is left alone. The tracking protects the pool's own starts in flight; the age protects
a runner that another controller is creating right now and a failed start still being cleaned up. The
registration is removed first: it can no longer be found
once the sandbox is gone, and GitHub refuses the removal for a runner that has a job, in which case the
sandbox is kept until a later pass. A sandbox that a runner just left is briefly untracked while it
is being deleted, so it may be deleted by both; deleting is repeatable.

## Kits

A sandbox is composed from exactly one **workload kit** (the root filesystem) and any
number of **mixin kits** (overlays and declarations such as lifecycle hooks and network
policy). A pool is fully described by its list of kit references; there is no other
customization mechanism.

- The project publishes a base runner workload kit: Ubuntu 24.04, the GitHub Actions
  runner, git and the Docker engine binaries.
- Light customization uses mixin kits: tools and configuration under `/home/agent`, hooks,
  network policy. The Sandboxes API description says the layers of a mixin on the cloud
  sandbox service may hold only regular files under `/home/agent`, without links, so a mixin
  is not meant to install system packages; [kits.md](kits.md) records what was observed.
- Heavy customization means building your own workload kit `FROM` the base image and
  referencing it in the pool.

## Scaling and reliability

- One listener per pool, restarted with a backoff when it fails, and one goroutine per runner start or watch. Sandbox creation is
  bounded by a limit shared by all pools.
- Scaling relies on the job counts reported by GitHub's scale set protocol, so no webhooks
  can be missed.
- Leak guards: the server-side sandbox timeout (cloud service only), plus adoption at start and the periodic orphan cleanup.
- One active controller per scale set. High availability means restarting fast and
  reconciling; horizontal scale means splitting pools across controller instances.

## Known limits

- Sandboxes cannot be listed by label or filtered by name prefix, so the controller lists them
  all and filters by display-name prefix itself.
- A process started in a sandbox through the API keeps running with no client attached, and the
  controller detects its exit by polling.
- The sandbox deadline is not reported back, and process output retention is limited, so
  runner logs are to be streamed out as they are produced. The provisioner only logs the end of
  the output of a runner that failed.
- Two controllers serving the same pool of the same GitHub target are not supported: they would fight
  over the same runners, and the one that does not track a runner treats it as an orphan after
  15 minutes. The same pool name on different GitHub targets is safe, because the installation marker
  keeps their sandboxes apart.
- Local sandboxes carry no labels, because the daemon refuses them; the markers are environment variables that the jobs
  can read. Local sandboxes have no server-side deadline, do not check the total capacity of the host (`maxRunners` is the only
  guard), refuse a size larger than the host, and need pool names that are valid hostnames. The sandboxes of a controller
  that never comes back stay until they are deleted by hand. See [operations](operations.md#what-differs-from-the-cloud-service).
- Not in the first version: several controller replicas per pool, macOS and Windows runners,
  shared build caches between runners, a hosted UI.
- Not yet measured: the time from job queued to runner ready, expected to be dominated by
  sandbox creation (a first probe measured about 5 seconds for the creation alone). A non-zero
  `minRunners` keeps warm runners for pools that need low latency.

## Implementation status

| Component | Status |
|-----------|--------|
| Command line skeleton (`sbx-gha version`) | done |
| Configuration loading and validation (`sbx-gha config validate`) | done |
| Sandbox provisioner | done |
| Scaler (scale set listener and scaling loop) | done |
| Controller (`sbx-gha run`: one listener per pool, restart with backoff, shutdown) | done, including adoption of the runners of a previous process, see [operations](operations.md) |
| Adoption at start and periodic orphan cleanup | done; adoption of an idle runner is exercised against the real services by the end-to-end test, the orphan cleanup by unit tests |
| Further failure handling | not started |
| Base runner kit ([kits](kits.md)) | built, validated and smoke-tested in CI; jobs run on it through the end-to-end test (shell steps, `docker run`, `docker build`, `sudo`, and common actions: checkout, setup-go, cache, upload-artifact, a container action) |
| End-to-end test ([development](development.md#end-to-end-test)) | done: a real job, two at once, and a controller restart whose successor adopts the warm runner and runs a job on it, on sandbox runners; runs on pull requests that touch the code |
| Local sandboxes (`sandboxes.deployment: local`) | done: unit-tested against a fake daemon on a Unix socket, including the SDK path, and the end-to-end test (a job with Docker steps, two jobs at once, a restart with adoption) passes in CI on a real `sbx` 0.57.0 daemon on an Ubuntu runner; not run on Windows, nor with the orphan cleanup, see [operations](operations.md#what-was-verified) |
| Observability | done: logs on stderr in text or JSON, `/healthz`, `/readyz` and Prometheus `/metrics` on an optional address, see [operations](operations.md#http-endpoints) |
