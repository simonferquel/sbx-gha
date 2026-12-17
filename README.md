# sbx-gha

sbx-gha runs a scalable fleet of ephemeral GitHub Actions self-hosted runners on
Docker cloud sandboxes. Each runner gets its own sandbox, runs one job, and the
sandbox is deleted afterwards. Runner environments are customized with sandbox
kits.

## Status

Early: **not usable yet**. Only the command line skeleton exists (`sbx-gha version`).
The architecture is designed but not implemented; see the implementation status
table in the architecture page.

## Documentation

- [docs/architecture.md](docs/architecture.md): what sbx-gha is going to do and how
- [docs/development.md](docs/development.md): building, testing and contributing
- [AGENTS.md](AGENTS.md): entry point for contributors, human or agent

## Licence

Apache License 2.0, see [LICENSE](LICENSE).
