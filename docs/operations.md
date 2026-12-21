# Running the controller

`sbx-gha run --config <file>` is the long-running controller. It loads and validates the
[configuration](configuration.md), then serves every pool until it receives a signal.

For each pool it makes sure the runner scale set exists (creating it, or updating its labels), opens a
message session, and feeds the jobs GitHub assigns to the scaler of the pool, which starts and removes
runner sandboxes (see [architecture](architecture.md)). Pools run independently: a pool whose GitHub
calls fail does not stop the others.

## Credentials

Credentials come from the environment only, never from flags or the configuration file. A missing
variable (empty, or only whitespace) is reported by name at start-up and the command exits with code 1.

The controller replaces the Docker token, the GitHub token and the GitHub App private key with
`[redacted]` in its logs and in start-up errors whenever they appear verbatim. Tokens that the libraries
obtain at run time, such as GitHub App installation tokens and message queue tokens, are not known to
the redactor. The errors of the GitHub library carry request URLs and response bodies, not request
headers, so credentials sent in headers do not show up in them.

| Variable | Needed when | Content |
|----------|-------------|---------|
| `SBX_GHA_DOCKER_USERNAME` | `sandboxes.deployment` is `cloud`, the default | Docker Hub user name of the account that owns the sandboxes |
| `SBX_GHA_DOCKER_PAT` | `sandboxes.deployment` is `cloud`, the default | Docker personal access token of that account |
| `SBX_GHA_GITHUB_TOKEN` | the configuration has no `github.app` section | GitHub personal access token |

With a `github.app` section, the controller authenticates as that GitHub App instead: the client ID and
installation ID come from the configuration, and the private key is read from the file named by
`github.app.privateKeyFile`. `SBX_GHA_GITHUB_TOKEN` is then ignored.

### GitHub permissions

The permissions below come from GitHub's documentation of how Actions Runner Controller authenticates
to the scale set API, which uses the same API. Only one case has been checked against this controller: the
fine-grained personal access token on a repository, with the permissions given in the observation below.

- GitHub App on a repository: repository permission Administration (read and write) and Metadata (read),
  plus the organization permission Self-hosted runners (read and write).
- GitHub App on an organization: Metadata (read) and the organization permission Self-hosted runners
  (read and write).
- GitHub App on an enterprise: not supported by that documentation.
- Classic personal access token: the `repo` scope for a repository, `admin:org` for an organization.
- Fine-grained personal access token: Administration (read and write) for a repository; Administration
  (read) and Self-hosted runners (read and write) for an organization.

Observed on 2026-12-17, on one account: a fine-grained personal access token limited to one private
repository, with the repository permissions Administration (read and write) and Actions (read and write),
was enough for the controller to create the scale set and to register just-in-time runners, and for the
[end-to-end test](development.md#end-to-end-test) to delete the scale set with the same token. The runs never
showed the controller removing a runner registration: every runner took a job, and GitHub removes those itself.
The token held both permissions together, and the test itself uses the Actions permission to dispatch
workflows and cancel runs, so this shows neither that Administration alone is enough nor whether the
controller needs Actions. Organization and enterprise scopes, and GitHub Apps, have not been exercised.

### Docker credentials

With the default `cloud` deployment, the controller creates sandboxes on the Docker cloud sandbox service with the user name and personal
access token, set in `SBX_GHA_DOCKER_USERNAME` and `SBX_GHA_DOCKER_PAT`. Everything that ran so far ran on one
Docker account. The scopes the token needs are not verified, and nothing else is known about what an account needs
to create cloud sandboxes. The credentials are first used right after
`pool started`, when the pool lists the sandboxes of the account to adopt the runners an earlier controller left.
From the code, not observed: Docker credentials that the service rejects make that listing fail, so the pool logs
`pool listener stopped, restarting` again and again with an error beginning `adopt existing runners`, `/readyz`
answers `503`, and no runner starts (see [failures and restarts](#failures-and-restarts)); it is not a start-up error. Sandbox operations are polled every 2 seconds to keep the request rate of the fleet
well under the 2500 requests per minute the service allows per account. With the `local` deployment the controller
needs no Docker credential and does not read these variables, see [local sandboxes](#local-sandboxes).

## Local sandboxes

With `sandboxes.deployment: local` in the [configuration](configuration.md), the runner sandboxes are created on the
sandbox daemon (`sandboxd`) of the machine the controller runs on, through the same API and SDK as the cloud
sandboxes. One deployment serves every pool of a controller.

```yaml
sandboxes:
  deployment: local
  socket: /path/to/sandboxd.sock   # optional: without it, the default location of the daemon
```

### Prerequisites

- `sbx` 0.57.0 or later, with the Runtime backend turned on: the daemon serves the `/v0` API only with it, and
  answers `503` to the creation of a sandbox without it. On 0.57.0 the daemon started and served `/v0` only with both
  `DOCKER_SANDBOXES_FEATURE_RUNTIME_BACKEND=true` and `DOCKER_SANDBOXES_ALLOW_EXPERIMENTAL_FEATURES=true` in its
  environment: with neither, or only the first, it exited with `ensure daemon: daemon exited unexpectedly`. Other ways to
  turn the backend on, such as the `feature.runtime-backend` setting, were not tried. The recipe below is what the CI job does.
- KVM: the daemon runs the sandboxes in virtual machines, so `/dev/kvm` must exist and be usable by the user the daemon
  runs as. The CI job runs `sudo chmod 666 /dev/kvm`.
- `sbx login`, done as the user the daemon runs as. The daemon admits a request only when it holds a login (`401`
  otherwise), and pulls the kits with that login. The controller sends no credential to the daemon and gives it none, so
  `SBX_GHA_DOCKER_USERNAME` and `SBX_GHA_DOCKER_PAT` are not needed and are not read. `SBX_GHA_GITHUB_TOKEN` or the
  GitHub App key is still needed.
- `sbx policy init`, once.
- A socket the controller can open. `sbx daemon status --json` shows where the daemon listens; set it as
  `sandboxes.socket` when it is not at the default location. On Windows the socket is a named pipe
  (`\\.\pipe\<name>`); that case is handled by the SDK and was not exercised.

`sbx-gha config validate` checks the shape of the section, not the socket: a wrong path is reported by `sbx-gha run`.

The recipe that ran, as the CI job `end-to-end-local` does it on `ubuntu-latest` (Ubuntu 26.04), with the Docker Hub token
read from the environment and given on standard input:

```sh
export DOCKER_SANDBOXES_FEATURE_RUNTIME_BACKEND=true DOCKER_SANDBOXES_ALLOW_EXPERIMENTAL_FEATURES=true \
       DOCKER_SANDBOXES_DISABLE_UNLEASH=true DOCKER_CI=true DOCKER_HOST=
sudo chmod 666 /dev/kvm
gh release download v0.57.0 -R docker/sbx-releases -p DockerSandboxes-linux-amd64-ubuntu2604.deb   # sha256 checked
sudo apt-get install -y ./DockerSandboxes-linux-amd64-ubuntu2604.deb
printf '%s' "$DOCKERHUB_TOKEN" | sbx --no-input login --username "$DOCKERHUB_USERNAME" --password-stdin
sbx --no-input policy init balanced
sbx --no-input daemon restart
sbx daemon status --format json | jq -r .socket      # the socket to give to sandboxes.socket
```

`DISABLE_UNLEASH`, `DOCKER_CI` and an empty `DOCKER_HOST` come from the same set-up and were not tested one by one; whether
they are needed was not checked. The daemon takes the variables from the environment of the command that starts it, here
`sbx daemon restart`.

### Start-up check

With `local`, `sbx-gha run` makes one request to the daemon before it starts the pools, a listing of one
sandbox. When the daemon cannot be reached, holds no login or does not serve the API, the command exits with
code 1 and a message that names the socket and what to check: the daemon running with the Runtime backend,
`sbx login`, and `sbx policy init`. The wait for an unreachable socket is bounded at 30 seconds. The check
cannot tell that the Runtime backend is off when only the creation of a sandbox is refused: the pool then logs
`runner start failed` with the `503`, and retries.

### Kits

Kits must be OCI references to version 3 kits; a bare `docker.io/...` reference is accepted. The daemon only pulls
from the sources of its `kit.allowedSources` setting, which defaults to `docker.io/` and `dhi.io/`. See
[kits](kits.md#on-local-sandboxes).

### What differs from the cloud service

- **No server-side deadline.** The local daemon has no sandbox time limit: the controller creates the sandboxes
  without one and does not renew any. Its own limit, `jobTimeout` (see [runner lifetime](#runner-lifetime)),
  is the only one. The sandboxes of a controller that never comes back are not deleted, and stay until a
  controller adopts and deletes them or they are deleted with the `sbx` command line.
- **Sizes are checked against the host.** A pool `size` whose memory is above the total memory of the host is refused by
  the daemon at each creation, with `invalid_argument` on the field `resources` and the message "The request is
  invalid."; the daemon's debug log gives the reason, for example "memory 16384m exceeds the host's total memory of
  15.61GiB". Observed on a host with 4 CPUs and 16 GiB: `medium` was accepted, `large`, `xl` and `xxl` were refused.
  Whether a CPU count above the host's is refused on its own was not observed. The error is permanent: every start of
  the pool fails and backs off, and `runner start failed` shows `(field resources)`. Choose a smaller `size`, or none.
- **`maxRunners` is the only guard against oversubscription.** The daemon does not check the total
  capacity: the sum of `maxRunners` over the pools is the most sandboxes the controller creates, whatever the
  host can hold. Observed on a host with 4 CPUs and 16 GiB: 16 `small` sandboxes were created without a refusal, and the
  limit was the memory the sandboxes actually used, not a check: the host died when 14 sandboxes each held about
  1.5 GB. When the daemon is out of capacity to execute a process it answers `429`, which makes the start fail and
  retry after a delay.
- **The Docker engine** of a local sandbox is started by sbx 0.57.0 only for a workload image that carries the label
  `com.docker.sandboxes.start-docker="true"`, which the runner kit of this repository has. A kit without it gives a sandbox with no
  engine: `docker run`, `docker build` and container actions fail, and a workflow with a `docker://` step fails in "Set up
  job". See [kits](kits.md#the-docker-engine-on-local-sandboxes) for what was observed.
- **No labels.** The daemon refuses any label set by the caller when a sandbox is created, and reports the refusal as an
  invalid `kits` field (HTTP 400). The three markers that identify a runner sandbox, which are labels on the cloud
  service, are environment variables of the sandbox here: `SBX_GHA_POOL` (the pool name), `SBX_GHA_RUNNER` (the runner
  name) and `SBX_GHA_INSTALLATION` (an identifier of the GitHub target). Adoption and the orphan cleanup read them back the
  same way as the labels, and still require all three to match: a sandbox that does not carry them is never adopted
  or deleted, even when its name looks like a runner's. **Every process in the sandbox, the jobs of the workflow
  included, sees these variables.** None of them is secret.
- **Pool names** may contain only letters, digits and hyphens and must start with a letter or digit, because the
  name of a runner is the hostname of its sandbox. A pool named with an underscore is refused when the file is loaded.
- Reading the process of a stopped sandbox starts that sandbox again, and the daemon forgets its processes when it
  restarts. A runner whose process the controller cannot find any more is deleted by the adoption of the next controller.
- Idempotency keys are kept by the daemon in memory only: a daemon restart loses them.

### The daemon log and the JIT config

The controller gives each runner its just-in-time config as the environment of the process it starts in the sandbox, through the daemon.
At the daemon's default log level, which the CI job uses, `daemon.log` records that request as an access line with its size and
status and not its body: in the last 300 lines of the daemon log that two failed CI runs printed, each with the line of a
process start (`POST /v0/sandboxes/<id>/processes`, a request of about 4 KB), nothing held `ACTIONS_RUNNER_INPUT_JITCONFIG`. Whether a higher log level (for example `sbx daemon log-level set all debug`) records the
environment of a started process was not checked: do not raise the level on a host where that file is shared or kept, and treat the
log of a daemon at a higher level as possibly holding the JIT config, which is a single-use registration of a runner.

### What was verified

On 2026-12-21, in CI, on a GitHub-hosted `ubuntu-latest` runner (Ubuntu 26.04, 4 CPUs, about 16 GiB) with `sbx` 0.57.0
(`v0.57.0`, build 49778848696.1, the package `DockerSandboxes-linux-amd64-ubuntu2604.deb` of docker/sbx-releases), installed and
started as in the recipe above, the [end-to-end test](development.md#end-to-end-test) passed on local sandboxes: a job, two jobs at
once, and a controller restart whose successor adopted the warm runner by its environment markers and ran a job on it, then
the cleanup, which finds the sandboxes of the run by the same markers. The jobs ran the same workflow as on the cloud service,
`docker run`, `docker build` and a container action included, on the runner kit with the label that makes sbx start the Docker
engine, see [kits](kits.md#the-docker-engine-on-local-sandboxes). Each pool had `size: small` and two runners at most. The
same CI run passed on the cloud service.

What that run did not exercise: the orphan cleanup, a controller that is killed, several pools, a size larger than the host,
the `429` of a daemon out of capacity, a daemon restart (the idempotency keys and the process records it loses), a local
sandbox whose process cannot be found, a restrictive policy of the daemon, an arm64 host, and anything on Windows, where the named pipe of
the daemon is handled by the SDK and was never run. The size, capacity and label behaviours above were observed on the same
CI hosts with `sbx` 0.57.0 by raw requests to the daemon, outside the test. The unit tests run against a fake daemon, a Unix
socket server that serves the features of a local `sandboxd` 0.57.0; they cover the SDK path (no `timeout_seconds`,
no `on_timeout`, no label, the markers in the environment, no credential), the start-up check and the configuration rules.

## Choosing the pool in a workflow

A job runs on a pool when its `runs-on` is the pool name:

```yaml
jobs:
  build:
    runs-on: sbx-go
```

The controller creates the scale set of a pool with the pool name and the pool's `labels` as its labels, the
name first and duplicates removed. When the scale set exists already with other labels, it updates them
(`internal/scaler/scaleset.go`). **Only `runs-on: <pool name>` has been exercised.** Extra `labels`, a list in
`runs-on`, and the `self-hosted` label have not. GitHub's documentation of runner scale sets says that a workflow
references the scale set by its name, and that a scale set can have several labels that workflows can target in
`runs-on` ([concepts](https://docs.github.com/en/actions/concepts/runners/runner-scale-sets);
the documentation pages describe Actions Runner Controller and mention no `self-hosted` label). That is from
the documentation, not observed with this controller.

### Runner group

The controller always creates and looks up scale sets in the default runner group, whose ID is hard-coded as 1
(`internal/scaler/scaleset.go`); a pool cannot choose another group. For an organization, GitHub's documentation
says that every organization has a single default runner group, and that by default only private repositories
can access the runners of a runner group, unless that is overridden
([managing access to self-hosted runners](https://docs.github.com/en/actions/how-tos/manage-runners/self-hosted-runners/manage-access)).
From GitHub's documentation, not exercised: a job of a public repository of an organization may therefore stay
queued until the access of the group allows it. The same page recommends using self-hosted runners only with
private repositories. Only a repository target has been run.

## Logs

Logs are written to stderr by the standard `log/slog` handlers. The controller logs one line per pool at
start (`pool started`, with the scale set ID and the runner bounds), the runner lifecycle events of the
scaler and the provisioner, and one line at shutdown.

| Flag | Values | Default |
|------|--------|---------|
| `--log-format` | `text` (`key=value` lines) or `json` (one JSON object per line) | `text` |
| `--log-level` | `debug`, `info`, `warn` or `error` | `info` |

Any other value is a usage error: the command prints the problem and the usage, and exits with code 2.
The redaction of credentials described above applies to both formats.

The message listener of the GitHub library logs once per long poll, and a poll can last up to two minutes (`MessagePollTimeout` of the library).
Those lines are shown only at `--log-level debug`; they carry the number of the last message and the
number of assigned jobs, and are still labelled `level=INFO` in the output.

The lifecycle of a runner logs these lines. The scaler's lines carry the pool name; the sandbox lines come from the
provisioner and carry no `pool`.

- `runner started`, with `runner` and `sandbox`: the sandbox was created and the runner process started in it.
  The same message follows from the scaler, with `pool`, `runner` and `runnerID`: the pool registered the runner.
- `runner process exited`, with `runner`, `sandbox` and `exit_code=0`: the runner process ended normally. A warning
  `runner process failed`, with `exit_code` and `output_tail` (the last lines of the runner output), is logged for a
  non-zero exit code.
- `runner exited`, with `pool`, `runner` and `tookJob`: the pool noticed the end of a runner, and whether it had
  taken a job.
- `runner start failed`, a warning with `pool`, `runner` and `error`: a runner could not be started; the pool
  retries after a delay.
- `idle runner removed`, with `pool` and `runner`: an excess idle runner was deregistered and its sandbox deleted.
- `runner has a job, keeping it`, with `pool` and `runner`: the pool tried to remove an idle runner and GitHub answered
  that it has a job, so the runner is now counted busy.
- A warning `runner exceeded its time limit`, with `runner`, `sandbox` and `time_limit`: the controller deletes the
  sandbox of a runner older than `jobTimeout`.

Adoption and orphan cleanup log these lines, each with the pool name:

- `runner adopted`, with the runner name and its GitHub runner ID: a runner of an earlier controller was
  taken over.
- `deleted a runner left by an earlier controller`, with the runner, the sandbox and the reason
  (`runner process not running` or `not registered on GitHub`).
- `runner has a job, keeping its sandbox`, with the runner and the sandbox: GitHub refused to remove the
  registration of a runner that was found by the adoption or the orphan cleanup, so its sandbox is kept
  and examined again by the next orphan pass.
- A warning `the registration of a runner belongs to another scale set`, with the runner, the sandbox and the two
  scale set IDs: the sandbox and the registration are left alone.
- A warning `some existing runners could not be examined`, with the error naming them: adoption gave up
  on them after three attempts and the pool started.
- `deleted orphan sandbox`, with the runner, the sandbox and its age: a sandbox that no runner of the pool
  tracked for more than 15 minutes. No line is logged by a pass that finds none.
- Warnings when the sandbox listing, a registration lookup or a deletion fails during these steps; the
  failed step is retried, at the next pass for the orphan cleanup.

## HTTP endpoints

On 2026-12-18, in one run of the [end-to-end test](development.md#end-to-end-test) on one Docker account, a second
controller adopted the idle runner a stopped controller had left, `/healthz`, `/readyz` and `/metrics` answered and
showed it, and the runner took a job. That run did not cover a controller that is killed instead of stopped, several pools,
the orphan cleanup, or the time limit of an adopted runner; see [what the test covers](development.md#end-to-end-test).

When `controller.listenAddress` is set in the [configuration](configuration.md), the controller serves
these endpoints on that address; when it is absent, no HTTP server is started. The server speaks plain
HTTP with no authentication, so bind a loopback address or an address of a private network, and never
expose it to the internet. If the address cannot be bound, the command prints the error and exits with
code 1. On shutdown the server stops after the pools have stopped.

| Endpoint | Answer |
|----------|--------|
| `GET /healthz` | `200` with `ok` for as long as the process runs. It does not depend on GitHub or on the pools. |
| `GET /readyz` | `200` with `ok` when every pool has an open message session with its listener running. Otherwise `503` with the names of the pools that are not listening, one per line. A pool is not listening before its first start, while it is retrying after a failure, and while the controller shuts down. |
| `GET /metrics` | The metrics below in the Prometheus text format. |

A scrape configuration for Prometheus:

```yaml
scrape_configs:
  - job_name: sbx-gha
    static_configs:
      - targets: ["127.0.0.1:9090"]
```

## Metrics

The metrics are registered in a registry of their own, next to the standard Go runtime (`go_*`) and
process (`process_*`) metrics. Every pool metric carries the label `pool`, the name of the pool.
No label ever holds a runner name, a sandbox ID or a job ID, so the number of series depends only on the
number of pools.

| Metric | Type | Labels | Meaning |
|--------|------|--------|---------|
| `sbx_gha_build_info` | gauge | `version`, `commit` | Always 1; the labels tell what is running. |
| `sbx_gha_pool_runners` | gauge | `pool`, `state` | Runners the controller tracks, by `state`: `starting` (sandbox being created), `idle`, `busy` (has taken a job) or `removing` (an excess idle runner being deregistered). A runner whose job GitHub reported complete keeps its state until its process exits. |
| `sbx_gha_pool_assigned_jobs` | gauge | `pool` | Jobs assigned to the pool: the last `totalAssignedJobs` reported by GitHub, less one for each runner that exited after taking a job before GitHub reported the job complete. |
| `sbx_gha_pool_runners_min` | gauge | `pool` | `minRunners` of the configuration. |
| `sbx_gha_pool_runners_max` | gauge | `pool` | `maxRunners` of the configuration. |
| `sbx_gha_runner_starts_total` | counter | `pool`, `result` | Runner starts, with `result` `success` or `failure`. A start interrupted by the shutdown is not counted. |
| `sbx_gha_runner_start_duration_seconds` | histogram | `pool` | Time of successful starts, from the decision to start the runner until it is registered as started. It includes the wait for a free creation slot (`controller.maxConcurrentCreates`). Buckets: 2, 5, 10, 15, 30, 45, 60, 90, 120, 180, 300 and 600 seconds. |
| `sbx_gha_runner_exits_total` | counter | `pool`, `took_job` | Runners whose process exited, with `took_job` `true` or `false`. Idle runners that the controller removes itself are not counted. |
| `sbx_gha_pool_listening` | gauge | `pool` | 1 when the pool has an open message session with its listener running, else 0; the state `/readyz` reports. |
| `sbx_gha_listener_restarts_total` | counter | `pool` | Times the pool was retried after its listener, scale set lookup or message session failed, see [failures](#failures-and-restarts). A failed adoption attempt at start counts too: it goes through the same retry. |
| `sbx_gha_orphans_deleted_total` | counter | `pool` | Sandboxes of the pool that the orphan cleanup deleted, see [architecture](architecture.md#state). |

The pool gauges are read from the pool when Prometheus scrapes, so they are never older than the scrape.
Each counter series of a pool exists from the start of the controller, at 0.

## Failures and restarts

When the listener of a pool stops with an error, or the pool's scale set lookup or message session
creation fails, the controller logs a warning with the error and retries that pool after a delay. The
delay starts at 1 second, doubles at each consecutive failure up to 1 minute, and returns to 1 second
when the listener had been running for at least 5 minutes before it failed. The message session is
closed and created again at each retry; the pool keeps its runners across the restart.

Before its listener first starts, a pool adopts the runners that an earlier controller left (see
[architecture](architecture.md#state)). If the sandbox listing or a lookup on GitHub fails, the log
shows `pool listener stopped, restarting` with an error beginning `adopt existing runners`, and the pool
retries with the delay above without starting its listener, so it starts no runner until adoption has
succeeded once, and `/readyz` reports it as not listening until then. A listing that fails is retried without limit. A failure on some runners only, such as a
lookup on GitHub that keeps failing for one runner name, is retried up to the third attempt, which logs
`some existing runners could not be examined` and lets the pool start. Other pools are not affected.

A GitHub credential that is wrong or lacks a permission does not stop the controller: the first call
to GitHub fails and is retried with that delay, with the error in the logs.

## A job stays queued

Go through these in order. Run with `--log-level debug` when the logs show nothing: the message listener then logs
each long poll with the number of assigned jobs.

1. **`runs-on` is not the pool name.** It must be exactly the `name` of a pool of the configuration. The controller
   only hears about the jobs assigned to the scale sets of its pools, so a job that targets anything else leaves
   no trace in its logs.
2. **The pool never became healthy.** Look for the `pool started` line of the pool, and check that
   `pool listener stopped, restarting` does not repeat after it. When it does, its `error=` attribute says why. A token
   that GitHub rejects gives `Bad credentials` with a 401 and no `pool started` line, and the retry delay doubles from 1
   second to 1 minute (`retryIn=`). From the code, not observed: Docker credentials that the service rejects give
   `pool started`, then the same warning with an error beginning `adopt existing runners`, and no runner start at all.
   `/readyz` answers `503` with the pool name while the pool is not listening.
3. **Runners fail to start.** Look for `runner start failed` warnings. `sbx_gha_runner_starts_total{result="failure"}`
   rises with each one. A kit reference the sandbox service refuses shows here, at the first runner start.
4. **The pool is at its limit.** `sbx_gha_pool_runners` summed over its states, against `sbx_gha_pool_runners_max`
   (`maxRunners`). Jobs beyond that wait for a runner to finish.
5. **The runner group.** The controller uses the default runner group. For an organization, a repository that group
   does not allow gets no runner, see [runner group](#runner-group); from GitHub's documentation, not exercised.

## Runner lifetime

The controller stops a hung job by deleting its sandbox once the runner is older than the pool's
`jobTimeout`, counted from the creation of the sandbox or, when the runner has taken a job, from the
start of that job. An idle warm runner is replaced after `jobTimeout`. On the cloud service, the sandbox's own
time limit only covers sandboxes that no controller watches; local sandboxes have no such limit, see
[local sandboxes](#what-differs-from-the-cloud-service). A runner adopted after a restart is limited as described in
[known limits](#known-limits).

## Signals and shutdown

On SIGINT or SIGTERM the controller stops the listeners, gives each pool up to 30 seconds to stop its
goroutines, closes the message sessions and exits with code 0. A second signal exits at once with
code 1, without cleanup.

Shutdown does not delete anything: runners stay registered, their sandboxes keep running until their
time limit deletes them (on local sandboxes, which have none, the next controller does), and the scale sets stay in place. The next controller adopts the runners
that are still running and deletes the others.

## Running as a long-lived process

What has been verified:

- Only one process may serve a given pool of a given GitHub target, see [known limits](#known-limits).
- SIGTERM stops the controller cleanly: it logs `shutting down`, exits with code 0, and leaves the runners in place
  (checked with a controller started with placeholder credentials, and by the end-to-end test with real ones).
- A restarted controller adopts the runners that are still running, see [signals and shutdown](#signals-and-shutdown).
- Credentials come from the environment only, and the GitHub App key file is read once, at start.

From the code, not exercised: one controller process serves all the pools of a configuration (several pools in one
process have not run).

The unit below is an example for a systemd host. It is **an example, not exercised by the tests**. It keeps
the credentials in an environment file that only root can read, and gives the process longer than its shutdown
(up to 30 seconds for the pools, 10 for closing the message sessions and 5 for the HTTP server) before systemd
kills it, because a controller that is killed was not exercised. A configuration error exits with code 1; the start
limit keeps systemd from restarting it forever.

`/etc/systemd/system/sbx-gha.service`:

```ini
[Unit]
Description=sbx-gha controller
After=network-online.target
Wants=network-online.target
StartLimitIntervalSec=300
StartLimitBurst=5

[Service]
User=sbx-gha
EnvironmentFile=/etc/sbx-gha/environment
ExecStart=/usr/local/bin/sbx-gha run --config /etc/sbx-gha/config.yaml
Restart=on-failure
RestartSec=5s
TimeoutStopSec=60s

[Install]
WantedBy=multi-user.target
```

`/etc/sbx-gha/environment`, owned by root with mode `0600`, with one `NAME=value` per line and no `export`:

```
SBX_GHA_DOCKER_USERNAME=<your Docker user name>
SBX_GHA_DOCKER_PAT=<your Docker token>
SBX_GHA_GITHUB_TOKEN=<your GitHub token>
```

With a GitHub App, leave out `SBX_GHA_GITHUB_TOKEN`, and make the key file owned by the `sbx-gha` user with mode
`0400`.

To install and start it, as root (also an example, not exercised):

```sh
useradd --system --no-create-home --shell /usr/sbin/nologin sbx-gha
install -m 0755 bin/sbx-gha /usr/local/bin/sbx-gha
install -d -m 0755 /etc/sbx-gha
install -m 0644 sbx-gha.yaml /etc/sbx-gha/config.yaml       # the configuration holds no secret
install -m 0600 -o root -g root environment /etc/sbx-gha/environment
systemctl daemon-reload
systemctl enable --now sbx-gha
journalctl -u sbx-gha -f                                     # the logs, on stderr, end up in the journal
```

The controller reads its credentials once, at start. After replacing a token, because it expired or was rotated,
edit the environment file and run `systemctl restart sbx-gha`.

## Upgrading

Stop the controller with SIGTERM (`systemctl stop sbx-gha` for the unit above), replace the binary, and start it
again with the same configuration. At start, the new process adopts the runners that are still running and
deletes the ones that are not, so idle warm runners carry over; adopting an idle runner was checked against the
real services. A runner that is running a job when the old process stops keeps running. The new process counts an adopted runner
as idle, and its time limit counts from the adoption, at the latest one `jobTimeout` after the creation of its sandbox (see [known limits](#known-limits)); it marks the runner busy
only if a scale-down tries to remove it and GitHub answers that it has a job (the log line `runner has a job, keeping it`).
Not verified on the real services: a restart while a job runs, jobs that were queued while no controller ran, and
runners started by a different version of the controller.

## Exit codes

| Code | Meaning |
|------|---------|
| 0 | Clean shutdown, or `--help` |
| 1 | Invalid configuration, missing credential, a client that could not be created, a local sandbox daemon that cannot be used, or an HTTP address that could not be bound |
| 2 | Wrong command line, including an invalid `--log-format` or `--log-level` |

`sbx-gha config validate --config <path>` exits with 0 and prints `<path>: configuration is valid`; with 1 and the
problems on stderr when the file cannot be read or is invalid; with 2 for a wrong command line.

## Known limits

- For each pool, at start and every 5 minutes, the controller lists every sandbox of the Docker account (of the daemon,
  with local sandboxes), because the service has no prefix or label filter. For each sandbox named like a runner of the pool
  that the pool does not already track, it makes one more request, and another for each of those that
  carries the controller's markers. In steady state, when the pool tracks all its runners, a pass costs the
  listing only.
- An adopted runner's time limit counts from its adoption, because the start of its job is unknown, but never from
  later than `jobTimeout` after the creation of its sandbox. A runner whose job started before the restart may
  therefore run up to its `jobTimeout` after the restart, within `createdAt + 2 × jobTimeout`: an idle runner is
  replaced after `jobTimeout`, so a job starts at the latest then and may run for `jobTimeout`. A restart loop cannot
  extend the life of a sandbox beyond that bound, and a sandbox already past it is deleted as soon as it is adopted. A
  runner adopted idle that then takes a job gets a fresh limit from the start of the job. The bound does not cover one
  case: a job assigned while no controller was running, to a runner that had idled past `jobTimeout`, can be cut
  before it has run for `jobTimeout`. On the cloud service the sandbox's own time limit already deletes such a runner
  at `createdAt + jobTimeout`. The rule is the same for both deployments.
- The scale set of a pool is looked up or created until that first succeeds, and not again. If it is
  deleted on GitHub while the controller runs, the pool retries every minute against the deleted
  scale set until the controller is restarted.
- Two controllers serving the same pool of the same GitHub target are not supported: they would fight
  over the same runners, and the one that does not track a runner deletes it as an orphan after
  15 minutes. The same pool name on different GitHub targets is safe, even on one Docker account:
  sandboxes carry a marker (a label, or an environment variable with local sandboxes) identifying the GitHub target,
  and a sandbox without it is never adopted or deleted.
- Starting a controller soon after another one stopped may find the previous message session still
  open on the service. On 2026-12-18, in one run of the end-to-end test on one account, a controller started right
  after its predecessor exited opened its session at once ([development](development.md#observed-timings)); the retry
  with a delay remains the expected recovery if it does not.
- The HTTP endpoints have no TLS and no authentication, and `/readyz` reports on the listeners only: it
  does not tell whether sandboxes can be created.
