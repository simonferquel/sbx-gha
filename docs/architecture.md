# Architecture

This page describes the **target architecture**. Most of it is not implemented yet;
the [implementation status](#implementation-status) table says what exists.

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
   - creates a sandbox from the pool's kits, with labels, a display name
     `<pool>-<random>`, and a server-side timeout set to delete the sandbox, as a leak guard;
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

`internal/provisioner` runs each runner in a Docker cloud sandbox, through the
[sandbox SDK](https://github.com/docker/sandbox-sdk). It is the implementation of the scaler's
`Provisioner` and `Instance` interfaces.

- **Creation.** The sandbox is created from the pool's kits, in the order of the configuration with
  their arguments, and from the pool's size preset (the service default when the pool has none). Its
  display name is the runner name, and its labels are `sbx-gha-pool` (the pool name) and
  `sbx-gha-runner` (the runner name). The creation carries an idempotency key derived from the
  runner name, so a retried request cannot create a second sandbox. The secrets that the account
  marks as default are not bound to the sandbox, because it runs workflow code.
- **Time limit.** The sandbox has a time limit equal to the pool's `jobTimeout`, with the action
  delete when it expires. When the runner takes a job, `JobStarted` restarts the limit to the full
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
  sandboxes that no controller watches, such as after a controller crash. A `jobTimeout` of zero
  or less enforces no deadline.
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

## State

There is no database. State is rebuilt from two sources: GitHub (the scale set and its
runners) and the list of sandboxes carrying the controller's naming prefix. On start, the
controller adopts healthy sandboxes and deletes orphans. On shutdown it stops starting runners
and leaves the sandboxes, the runners and the scale set in place.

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
- Leak guards: the server-side sandbox timeout, plus reconciliation at start and periodically.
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
- Runners left by a previous controller process are not tracked by the next one until adoption lands; see [operations](operations.md#known-limits).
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
| Controller (`sbx-gha run`: one listener per pool, restart with backoff, shutdown) | done; does not adopt runners of a previous process yet, see [operations](operations.md) |
| Reconciliation and failure handling | not started |
| Base runner kit ([kits](kits.md)) | built, validated and smoke-tested in CI; jobs run on it through the end-to-end test (shell steps, `docker run`, `docker build`, `sudo`) |
| End-to-end test ([development](development.md#end-to-end-test)) | done: a real job, and two at once, on sandbox runners; runs on pull requests that touch the code |
| Observability | done: logs on stderr in text or JSON, `/healthz`, `/readyz` and Prometheus `/metrics` on an optional address, see [operations](operations.md#http-endpoints) |
