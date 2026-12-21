# sbx-gha

sbx-gha runs a scalable fleet of ephemeral GitHub Actions self-hosted runners on
Docker sandboxes, in the cloud or on the machine of the controller. Each runner gets its own sandbox, runs one job, and the
sandbox is deleted afterwards. Runner environments are customized with sandbox
kits.

## Status

Early. It works end to end on one account: a controller (`sbx-gha run`) serving one repository with a
fine-grained personal access token runs real jobs on sandbox runners, including after a controller
restart. Organization and enterprise URLs and GitHub Apps are accepted by the configuration but have not been
run against the real services; the [architecture](docs/architecture.md) page lists what is done and
what is not.

## Documentation

- [docs/quickstart.md](docs/quickstart.md): from nothing to a job running on a sandbox runner, for one repository
- [docs/operations.md](docs/operations.md): running the controller, logs, metrics, troubleshooting, known limits
- [docs/configuration.md](docs/configuration.md): reference of the configuration file
- [docs/kits.md](docs/kits.md): the base runner kit and how to customize it
- [docs/architecture.md](docs/architecture.md): how sbx-gha works and what is implemented
- [docs/development.md](docs/development.md): building, testing and contributing
- [AGENTS.md](AGENTS.md): entry point for contributors, human or agent

## License

Apache License 2.0, see [LICENSE](LICENSE).
