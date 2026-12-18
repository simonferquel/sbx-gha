# sbx-gha

sbx-gha runs a scalable fleet of ephemeral GitHub Actions self-hosted runners on
Docker cloud sandboxes. Each runner gets its own sandbox, runs one job, and the
sandbox is deleted afterwards. Runner environments are customized with sandbox
kits.

## Status

Early. The configuration, the pool scaler, the sandbox provisioner, the `sbx-gha run` controller
(with health and metrics endpoints) and the base runner kit exist. An end-to-end test runs real GitHub
Actions jobs on sandbox runners, including after a controller restart; see the implementation status table in the architecture page.

## Documentation

- [docs/architecture.md](docs/architecture.md): what sbx-gha is going to do and how
- [docs/development.md](docs/development.md): building, testing and contributing
- [AGENTS.md](AGENTS.md): entry point for contributors, human or agent

## License

Apache License 2.0, see [LICENSE](LICENSE).
