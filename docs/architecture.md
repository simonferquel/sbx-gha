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
2. The controller's listener for that pool receives updated statistics. The target runner
   count is `min(maxRunners, minRunners + assigned jobs)`.
3. For each missing runner, the controller:
   - asks GitHub for a just-in-time (JIT) runner config, a single-use registration;
   - creates a sandbox from the pool's kits, with labels, a display name
     `<pool>-<random>`, and a server-side timeout set to delete the sandbox, as a leak guard;
   - starts the runner process in the sandbox, passing the JIT config in the process
     environment only.
4. The runner takes one job and exits. The controller sees the process exit and deletes the
   sandbox. If the runner died before taking a job, the controller also removes its
   registration from GitHub.

The JIT config is deliberately never passed through kits, sandbox environment or kit
arguments, because all of those are readable on the sandbox.

## State

There is no database. State is rebuilt from two sources: GitHub (the scale set and its
runners) and the list of sandboxes carrying the controller's naming prefix. On start, the
controller adopts healthy sandboxes and deletes orphans. On shutdown it leaves the scale set
in place.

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

- One goroutine per pool; sandbox creation is bounded by a worker limit.
- Scaling relies on the job counts reported by GitHub's scale set protocol, so no webhooks
  can be missed.
- Leak guards: the server-side sandbox timeout, plus reconciliation at start and periodically.
- One active controller per scale set. High availability means restarting fast and
  reconciling; horizontal scale means splitting pools across controller instances.

## Known limits

- Sandboxes cannot be listed by label, so the controller filters by display-name prefix.
- The sandbox deadline is not reported back, and process output retention is limited, so
  runner logs are streamed out as they are produced.
- Not in the first version: several controller replicas per pool, macOS and Windows runners,
  shared build caches between runners, a hosted UI.
- Not yet measured: the time from job queued to runner ready, expected to be dominated by
  sandbox creation. A non-zero `minRunners` keeps warm runners for pools that need low latency.

## Implementation status

| Component | Status |
|-----------|--------|
| Command line skeleton (`sbx-gha version`) | done |
| Configuration loading and validation (`sbx-gha config validate`) | done |
| Sandbox provisioner | not started |
| Scaler (scale set listener and scaling loop) | not started |
| Reconciliation and failure handling | not started |
| Base runner kit ([kits](kits.md)) | built, validated and smoke-tested in CI; sandbox creation checked on the cloud service, no job run yet |
| Observability (logs, metrics, health endpoint) | not started |
