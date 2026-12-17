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
| `internal/scaler/` | The scaling logic of one pool on top of `github.com/actions/scaleset`, against interfaces for the sandbox side |
| `internal/configdoc/` | The generator of `docs/configuration.md`, run by `make docs`, with its drift test |
| `examples/` | Example configuration, loaded by a test |
| `internal/docscheck/` | The documentation check run by `go test`: relative links resolve and `docs/` matches the map in `AGENTS.md` |
| `kits/` | The base runner kit (`runner/`) and its smoke test |
| `docs/` | Documentation, indexed by the map in `AGENTS.md` |
| `.github/workflows/ci.yml` | The CI workflow |
| `.github/workflows/kits.yml` | Builds, validates and publishes the kits |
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
