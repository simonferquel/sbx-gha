# Development

## Toolchain

- Go 1.27.3 (the version in `go.mod`). With `GOTOOLCHAIN=auto`, the `go` command downloads it when your installed Go is older.
- `make`.
- golangci-lint v2.16.0, built with Go 1.27.3 or later, because a linter built with an older Go refuses to analyse a `go 1.27.3` module:

  ```sh
  go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0
  ```

- To build the kits locally: Docker with Buildx, and `kit-tck` v3.0.0-m.14 from the
  [sandbox-kit-spec releases](https://github.com/docker/sandbox-kit-spec/releases/tag/v3.0.0-m.14)
  (there is no `go install` path). Put the binary on your `PATH`, or pass `KIT_TCK=/path/to/kit-tck` to make.

## Make targets

The targets and what each one checks are listed in [AGENTS.md](../AGENTS.md#verifying-a-change).
`make verify` runs all of them and is the command to run before pushing.

`make docs` is the one target that writes files: it regenerates [docs/configuration.md](configuration.md) from the doc comments and tags of `internal/config/config.go`.
Run it after changing a configuration field or its comment, and commit the result. `make test` fails when the committed page differs from the generated one.

The kit targets `make kits`, `make kits-validate` and `make kits-smoke` need Docker and are not
part of `make verify`; see [kits.md](kits.md#building-and-validating-locally).

## Repository layout

| Path | Contents |
|------|----------|
| `cmd/sbx-gha/` | The `sbx-gha` binary: command dispatch and `main` |
| `internal/config/` | Configuration types, loading and validation |
| `internal/provisioner/` | The scaler's `Provisioner` and `Instance` on Docker cloud sandboxes, through the sandbox SDK, and the listing of the runners an earlier controller left |
| `internal/controller/` | The composition behind `sbx-gha run`: credentials, one supervised listener per pool, adoption of existing runners and orphan cleanup, backoff, shutdown, secret redaction in logs, the health and metrics endpoints |
| `internal/metrics/` | The Prometheus registry and the collector that reads the pools at scrape time; the only package that imports Prometheus |
| `internal/scaler/` | The scaling logic of one pool on top of `github.com/actions/scaleset`, against interfaces for the sandbox side |
| `internal/e2e/` | The end-to-end test (build tag `e2e`): the controller binary, a private GitHub repository and the sandbox service; `testdata/job.yml` is a copy of the workflow it dispatches |
| `internal/configdoc/` | The generator of `docs/configuration.md`, run by `make docs`, with its drift test |
| `examples/` | Example configuration, loaded by a test |
| `internal/docscheck/` | The documentation check run by `go test`: relative links resolve and `docs/` matches the map in `AGENTS.md` |
| `kits/` | The base runner kit (`runner/`) and its smoke test |
| `docs/` | Documentation, indexed by the map in `AGENTS.md` |
| `.github/workflows/ci.yml` | The CI workflow |
| `.github/workflows/kits.yml` | Builds, validates and publishes the kits |
| `.github/workflows/cloud-tests.yml` | The cloud tests workflow |
| `.github/workflows/e2e.yml` | The end-to-end test workflow |
| `.golangci.yml` | Linter configuration |

The documentation check run by `make test` understands inline Markdown links only (link text in square brackets followed by the target in parentheses), not reference-style links.

## Version information

`make build` writes `bin/sbx-gha` and injects `main.version` and `main.commit` with
`-ldflags` from `git describe` and `git rev-parse`. Override them with `make build VERSION=... COMMIT=...`.

## Continuous integration

`.github/workflows/ci.yml` runs on pull requests and on pushes to `main`. It has read-only
repository permissions, uses no secrets, and pins third-party actions by commit SHA.
It runs `make build`, `make vet` and `make test`, then golangci-lint through its
official action, at the same version as the one named above. Running `make verify` locally reproduces it.

When you bump an action or the linter version, update the pinned SHA and the version comment together.

`.github/workflows/kits.yml` is separate from `ci.yml`. On pull requests touching `kits/` it builds
the kit natively on amd64 and arm64 runners, validates it with `kit-tck` and smoke-tests the
runner image. A separate job builds and validates the kit for both platforms, without pushing, as
publishing does. These jobs have read-only permissions and no secrets. On `main` it also publishes the kit; that
job alone uses the Docker Hub secrets. See [kits.md](kits.md#publishing).

## Cloud tests

`internal/provisioner/cloud_test.go` runs the provisioner against the real sandbox service. It has the build tag `cloud`, so
`make test` does not run it. It needs the credentials of a Docker Hub account in `DOCKERHUB_USERNAME` and `DOCKERHUB_TOKEN`
(a personal access token), and skips itself when they are empty:

```sh
go test -tags cloud -count=1 -v ./internal/provisioner/
```

The tests create micro sandboxes with a time limit of at most 5 minutes, named `sbx-gha-test-<run>-<case>`, and delete them when they
end. They cover the whole life of a runner (labels, JIT config reaching the process, time limit restart, wait, deletion), the end of a
wait when the sandbox is deleted, and the deletion of a sandbox whose time limit expired.
The account has other sandboxes, which the tests never touch: a sandbox is deleted only when its display name starts with `sbx-gha-test-` and its label `sbx-gha-pool` is `cloud-test`.
`TestCloudCleanup` deletes the leftovers of the current run (in CI, the names starting with `sbx-gha-test-<run id>-`; locally, any test run) under the same two conditions. The leftovers of other runs expire by their own time limit.
Lint and vet skip tagged files unless given the tag: use `go vet -tags cloud` and `golangci-lint run --build-tags cloud`.

`.github/workflows/cloud-tests.yml` runs them on pull requests that change `internal/provisioner/`, `go.mod`, `go.sum` or the workflow itself, with the
repository secrets `DOCKERHUB_USERNAME` and `DOCKERHUB_TOKEN`, and finishes with `TestCloudCleanup`. A newer push to a pull request cancels its older run; a cancelled run leaves its sandboxes to their time limit, 10 minutes at most. Runs of different pull requests may overlap. A pull request from
a fork has no access to the secrets: the workflow then skips the tests and says so in a notice.

## End-to-end test

`internal/e2e` runs the whole chain for real: the `sbx-gha` binary starts one pool on the private repository
`simonferquel-clanker/sbx-gha-e2e`, a workflow job dispatched there runs on a sandbox runner made from
`docker.io/simonferquel/sbx-gha:runner-latest`, and the controller scales and cleans up as designed.
The package has the build tag `e2e`, so `make test` does not run it, except the parser of the controller log,
which has no tag.

The test (`TestEndToEnd`) does the following, with a pool `e2e-<run id>` of size `small`, 0 to 2 runners
and a `jobTimeout` of 10 minutes:

1. Starts `sbx-gha run` and waits for the `pool started` log line. A GitHub token that cannot create the
   scale set shows up here as the `pool listener stopped, restarting` warning, and the test fails with its error.
   The controller then adopts the runners an earlier controller left (none, for a fresh pool name) before its listener
   starts: a failure of the sandbox listing shows up as the same warning.
2. Dispatches the workflow `job.yml` of the end-to-end repository with the pool name as `runs-on` and a unique
   run name, finds the run by that name and waits for it, at most 8 minutes. The job prints `uname -a`,
   `id` and the runner name, runs `docker run --rm hello-world` and `docker build`, and calls `sudo -n true`.
   The run must conclude with `success`. This first job is dispatched with the input `with_actions`, which adds
   steps that use actions: `actions/checkout` of the end-to-end repository with the job's `GITHUB_TOKEN`, then a
   shell step that checks a file is there; `actions/setup-go` with a fixed Go version, then `go version`;
   `actions/cache` on a small directory with a key unique to the run; `actions/upload-artifact` of one small
   file kept for one day; and a container action (`docker://alpine`, pinned by digest) running `uname -m`. The test
   reads the steps of the job from the GitHub API and requires each of them, and the post step of the cache,
   to be present with the conclusion `success`: a skipped or missing step fails the test.
3. Requires exactly one runner to have been started for the job, the one the job ran on, its sandbox to be
   gone soon after, and no sandbox of the pool to remain 60 seconds after the job completed.
4. Dispatches two jobs at once and requires two successful runs on two distinct runners, with the same
   sandbox checks.
5. Sends SIGTERM and requires exit code 0 within 60 seconds.
6. Runs the restart scenario, with the same pool and a configuration that keeps one warm runner
   (`minRunners: 1`) and serves the HTTP endpoints on a free loopback port:
   - A first controller is started, and the test waits for its warm runner to be started, to be online and idle on
     GitHub, and for `/readyz` to answer 200. The controller is stopped with SIGTERM, which must exit with code 0, and the
     sandbox of the warm runner must still exist. While it runs, `/metrics` must already show one idle runner and the pool listening.
   - A second controller is started on the same configuration. It must use the same scale set, log `runner adopted` for
     exactly that runner (the test fails at once on the lines that say this runner was deleted, kept because it has a job,
     left alone because it belongs to another scale set, or could not be examined or removed), answer 200
     on `/readyz`, and start no runner during the 60 seconds that follow. `/metrics`, read as plain
     text, must show one idle runner, none starting, the pool listening, no successful runner start and a
     `sbx_gha_build_info` series with value 1, and `/healthz` must answer 200.
   - A job is dispatched and must succeed on the adopted runner. Its sandbox must be gone soon after, and the second
     controller must have started exactly one other runner, the only sandbox of the pool 60 seconds after the job
     completed. `/metrics` must show one runner exit that took a job, one idle runner and one successful start.
   - The second controller is stopped with SIGTERM and must exit with code 0. The cleanup, which runs
     afterwards, removes the replacement runner and then checks that no sandbox, runner registration or scale set
     of the pool is left.

The test does not cover a controller that is killed instead of stopped, several pools, the orphan cleanup on the real
services (only the adoption at start), the time limit of an adopted runner, job-level `container:`, `services:`,
composite or reusable workflows, arm64, long jobs, a cache restored by a later run, or a restrictive network policy.
Each run leaves one cache entry and one artifact of one day in the end-to-end repository; the cleanup does not delete them.

The workflow that actually runs is `job.yml` on the `main` branch of the end-to-end repository, which is private.
`internal/e2e/testdata/job.yml` is a copy for reviewers; nothing enforces that the two are identical, so update both
together. The other scenarios dispatch without
`with_actions`, which defaults to false, so a change to `job.yml` there must keep accepting a dispatch without it: push
it to the end-to-end repository first, in a form that still works with the test on `main`, then change the test.

Each scenario runs only when the one before passed, and the restart scenario also needs the first controller to have exited
with code 0. When a job fails, the last 60 lines of its
log, read from the private end-to-end repository, are printed in the test log, which is public in CI.

### Guard rails

- At most 2 runners and sandboxes of a run alive at once, all of size `small`, each with the 10 minute sandbox time limit.
  The test has a budget of 10 minutes, followed by at most 1 minute of shutdown and 2 of cleanup, inside the `go test` timeout of 14 minutes
  (a timeout panic runs no cleanup); the workflow step is limited to 15. The three controllers of the test run one after
  the other on the same pool, never two at once, and the restart scenario serves HTTP on a loopback address only.
- The only GitHub repository the test registers runners on, or creates a scale set on, is the end-to-end repository.
- The Docker account has many other sandboxes. The test deletes a sandbox only when its display name is the pool name
  of the run followed by a dash and 8 hexadecimal characters and, after a refresh, its label `sbx-gha-pool` is the
  pool name.
- Cleanup runs at the end of the test and again in `TestEndToEndCleanup`, which a workflow step with `if: always()` runs:
  it cancels the workflow runs of the pool, deletes its sandboxes, removes its runners and deletes its scale set.
  The controller never deletes a scale set, so the test must.
- Logs are public in CI. The controller redacts the three credentials, the test logs no environment, header or request
  dump, and the job prints nothing secret. The secrets reach only the steps that need them.

### Observed timings

Observed on 2026-12-18 in the run of the first version with the steps that use actions, on one Docker cloud account:
the whole test took 358 seconds. The one-job scenario took 109 seconds, the two-jobs scenario 91 and the restart scenario 154.
The job of the one-job scenario ran for 22 seconds, of which the steps that use actions took about 11.

Observed on 2026-12-18 on one Docker cloud account, in the run of the first version of the restart scenario, not guarantees:
the whole test took 342 seconds and the workflow 6 minutes 24 seconds. The one-job scenario took 89 seconds, the two-jobs scenario 92 and the
restart scenario 156. In the restart scenario the first controller had its warm runner started 8 seconds after the pool
started, and the second controller, started right after the first one exited, had adopted that runner 2 seconds after the pool
started and was ready 3 seconds after it started, with no failed attempt to open the message session. The job
ran on the adopted runner. The second controller started its replacement runner when the job was assigned, about 10 seconds before the job
completed, not after it, so the replacement and the adopted runner were alive together for a few seconds.

### Running it by hand

It needs the three variables of [operations](operations.md#credentials) for an account that can use the end-to-end repository:
`SBX_GHA_DOCKER_USERNAME`, `SBX_GHA_DOCKER_PAT` and `SBX_GHA_GITHUB_TOKEN`, a fine-grained token limited to that repository with
Administration and Actions read and write. The tests skip themselves when one is empty.

```sh
go test -tags e2e -count=1 -timeout 14m -v -run '^TestEndToEnd$' ./internal/e2e/
```

The test builds the binary, unless `SBX_GHA_E2E_BINARY` names one. Outside CI the run is named `local-<unix time>`, printed at
the start of the log. After an interrupted local run, clean up with that name:

```sh
SBX_GHA_E2E_RUN_ID=local-1781000000 go test -tags e2e -count=1 -run '^TestEndToEndCleanup$' ./internal/e2e/
```

Lint and vet skip tagged files unless given the tag: use `go vet -tags e2e` and `golangci-lint run --build-tags e2e`.

### Running it on local sandboxes

Set `SBX_GHA_E2E_SANDBOXES=local` to run the test on the sandbox daemon of your machine instead of the cloud service
(the default is `cloud`; CI runs both). The configuration the test writes then has the `sandboxes` section,
and its own inspection and cleanup of sandboxes use a local client. The Docker variables are not needed; only
`SBX_GHA_GITHUB_TOKEN` is. `SBX_GHA_E2E_SANDBOXD_SOCKET` names the socket of the daemon when it is not at its default
location. The daemon must meet the [prerequisites](operations.md#prerequisites). A value other than `cloud` or `local`,
or a socket without `local`, fails the test. The job is the same as on the cloud service, with its Docker steps, so the
kit of the pool must have an engine: with sbx 0.57.0, the runner kit of this repository, which carries the label that makes sbx start
it (`runner-latest` has it once the change that added it is on `main` and published), see
[kits](kits.md#the-docker-engine-on-local-sandboxes). `SBX_GHA_E2E_RUNNER_KIT` names another kit reference than
`runner-latest`; CI sets it for a pull request that changes the kit.

### In CI

`.github/workflows/e2e.yml` runs on pull requests that change `cmd/`, `internal/`, `kits/`, `go.mod`, `go.sum` or the workflow,
and on manual dispatch. It has read-only repository permissions. The secrets `DOCKERHUB_USERNAME`, `DOCKERHUB_TOKEN` and
`E2E_GITHUB_TOKEN` are given as `SBX_GHA_DOCKER_USERNAME`, `SBX_GHA_DOCKER_PAT` and `SBX_GHA_GITHUB_TOKEN` to the steps that run the test
and the cleanup, never to the whole job. A pull request from a fork has no access to them: the workflow then skips and says so in a notice.
The concurrency group is the branch, so a pull request never has two runs at once: a newer push cancels the older run, and the
cleanup step of the cancelled run still executes. The run id and attempt of the workflow name the pool, so runs of different
pull requests do not touch each other's resources.

The workflow has three jobs:

- `kit` decides which kit both end-to-end jobs use, and says so in its log: `runner-latest`, on purpose, except for a pull
  request of this repository that changes `kits/`; the decision is the pull request's own changes to `kits/`, from its merge
  base with the base branch. For that one it builds the kit as the publish job of `kits.yml` does and
  pushes it to Docker Hub under an immutable candidate tag, `runner-<version>-<short sha of the pull request head>`, with the same
  secrets, so the test runs on the kit the pull request changes. It never moves `runner-latest` or `runner-<version>`, which only `main`
  moves, and it does not overwrite an existing candidate tag. Candidate tags accumulate in the Docker Hub repository. The kit reaches the jobs as a tag,
  because GitHub drops a job output that contains the value of a secret, and the repository name holds the Docker Hub user name.
  Each end-to-end job prints the tag it runs on and fails before the test when the tag is empty or does not match the decision of `kit`.
- `end-to-end` runs the test on the cloud service, with the Docker credentials as above.
- `end-to-end-local` runs the same test on a local sandbox daemon installed on the runner, `SBX_GHA_E2E_SANDBOXES=local`. It
  downloads the package of a pinned `sbx` release (0.57.0, its sha256 checked, for Ubuntu 26.04: the job fails with a message when
  `ubuntu-latest` is another version), makes `/dev/kvm` accessible, signs the daemon in with the Docker Hub credentials, read from
  the environment of that one step and given on standard input and never passed to the test, runs `sbx policy init balanced` and
  starts the daemon with the two environment variables that turn the Runtime backend on, see
  [operations](operations.md#prerequisites). The pool is named `e2e-local-<run id>`, the cloud one `e2e-<run id>`, so that the two
  jobs of one run share no scale set, runner name or workflow run. The cleanup step deletes the sandboxes of the
  run, whether the test passed or not, and the log of the daemon is printed when the job fails, without the lines that mention `JITCONFIG`, because the daemon
  starts the runner process with its just-in-time config in the environment; the step says how many lines it dropped.
