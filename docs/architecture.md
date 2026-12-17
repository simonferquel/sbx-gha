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

- One listener per pool, and one goroutine per runner start or watch. Sandbox creation is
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
  runner logs are streamed out as they are produced.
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
| Sandbox provisioner | not started |
| Scaler (scale set listener and scaling loop) | scaling logic done; not wired to a command yet |
| Reconciliation and failure handling | not started |
| Base runner kit ([kits](kits.md)) | built, validated and smoke-tested in CI; sandbox creation checked on the cloud service, no job run yet |
| Observability (logs, metrics, health endpoint) | not started |
