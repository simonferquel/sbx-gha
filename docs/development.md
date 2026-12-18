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
| `internal/provisioner/` | The scaler's `Provisioner` and `Instance` on Docker cloud sandboxes, through the sandbox SDK |
| `internal/controller/` | The composition behind `sbx-gha run`: credentials, one supervised listener per pool, backoff, shutdown, secret redaction in logs, the health and metrics endpoints |
| `internal/metrics/` | The Prometheus registry and the collector that reads the pools at scrape time; the only package that imports Prometheus |
| `internal/scaler/` | The scaling logic of one pool on top of `github.com/actions/scaleset`, against interfaces for the sandbox side |
| `internal/configdoc/` | The generator of `docs/configuration.md`, run by `make docs`, with its drift test |
| `examples/` | Example configuration, loaded by a test |
| `internal/docscheck/` | The documentation check run by `go test`: relative links resolve and `docs/` matches the map in `AGENTS.md` |
| `kits/` | The base runner kit (`runner/`) and its smoke test |
| `docs/` | Documentation, indexed by the map in `AGENTS.md` |
| `.github/workflows/ci.yml` | The CI workflow |
| `.github/workflows/kits.yml` | Builds, validates and publishes the kits |
| `.github/workflows/cloud-tests.yml` | The cloud tests workflow |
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
