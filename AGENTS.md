# AGENTS.md

sbx-gha runs a scalable fleet of ephemeral GitHub Actions self-hosted runners.
Each runner lives in its own Docker sandbox (cloud or local), runs exactly one job, and is
then deleted. Runner environments are customized with sandbox kits. It is
written in Go and ships as a single binary, `sbx-gha`.

The project is at an early stage: configuration, the pool scaler, the sandbox
provisioner, the `run` controller and the base runner kit exist, and an
end-to-end test runs real jobs on them, including after a controller restart. [docs/architecture.md](docs/architecture.md)
says what is planned and what is implemented.

## Documentation map

To **use** sbx-gha (set up a controller and run jobs on it), start at the
[quick start](docs/quickstart.md) and follow it from top to bottom. To **change** sbx-gha, read the
page below that matches your task before touching code.

| Page | What it covers |
|------|----------------|
| [docs/quickstart.md](docs/quickstart.md) | From nothing to a job running on a sandbox runner, for one repository and a personal access token |
| [docs/architecture.md](docs/architecture.md) | Architecture: pools, how a job gets a runner, state, kits, known limits, implementation status |
| [docs/configuration.md](docs/configuration.md) | Reference of the configuration file, generated from the Go types; `sbx-gha config validate` checks a file |
| [docs/kits.md](docs/kits.md) | The base runner kit: contents, contract with the controller, customizing a pool, what was checked on a cloud sandbox, building and publishing |
| [docs/operations.md](docs/operations.md) | Running the controller: `sbx-gha run`, environment variables and credentials, signals and shutdown, known limits |
| [docs/development.md](docs/development.md) | Toolchain, make targets, repository layout, how CI runs |

Read the page that matches your task before changing code.

## Verifying a change

Run `make verify` before pushing. It runs the targets below, which are also what CI runs.

| Target | What it checks |
|--------|----------------|
| `make build` | The binary compiles, with version and commit injected |
| `make vet` | `go vet` finds no suspicious constructs |
| `make test` | Unit tests pass with the race detector, including the documentation check (broken relative links, pages missing from the map above, map entries pointing to a missing page) |
| `make lint` | `golangci-lint` reports no issues |
| `make verify` | `build`, `vet`, `test` and `lint` |
| `make docs` | Regenerates `docs/configuration.md` from the configuration types; run it after changing a field or its comment, `make test` fails while the page is stale |

## Rules

- A change in behaviour, configuration or architecture updates the matching
  page under `docs/` in the same pull request. A new page is added to the
  documentation map above.
- Pull requests are small and additive.
- A pull request description stands on its own: what changed and why, how it
  was verified, and what is not covered.
- Never log secrets: GitHub just-in-time runner configs, tokens and private
  keys must not appear in logs, errors or sandbox arguments.
- Keep code self-explanatory; add a comment only for something the code cannot
  say, such as the reason for a workaround.
