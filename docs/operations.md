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
| `SBX_GHA_DOCKER_USERNAME` | always | Docker Hub user name of the account that owns the sandboxes |
| `SBX_GHA_DOCKER_PAT` | always | Docker personal access token of that account |
| `SBX_GHA_GITHUB_TOKEN` | the configuration has no `github.app` section | GitHub personal access token |

With a `github.app` section, the controller authenticates as that GitHub App instead: the client ID and
installation ID come from the configuration, and the private key is read from the file named by
`github.app.privateKeyFile`. `SBX_GHA_GITHUB_TOKEN` is then ignored.

### GitHub permissions

The permissions below come from GitHub's documentation of how Actions Runner Controller authenticates
to the scale set API, which uses the same API. They have not been checked against this controller yet.

- GitHub App on a repository: repository permission Administration (read and write) and Metadata (read),
  plus the organization permission Self-hosted runners (read and write).
- GitHub App on an organization: Metadata (read) and the organization permission Self-hosted runners
  (read and write).
- GitHub App on an enterprise: not supported by that documentation.
- Classic personal access token: the `repo` scope for a repository, `admin:org` for an organization.
- Fine-grained personal access token: Administration (read and write) for a repository; Administration
  (read) and Self-hosted runners (read and write) for an organization.

### Docker credentials

The controller creates sandboxes on the Docker cloud sandbox service with the user name and personal
access token. The scopes the token needs are not verified. The credentials are first used when the first
runner starts, so wrong Docker credentials show up as repeated `runner start failed` log lines, not as a
start-up error. Sandbox operations are polled every 2 seconds to keep the request rate of the fleet
well under the 2500 requests per minute the service allows per account.

## Logs

Logs are written to stderr by the standard `log/slog` text handler at level info. The controller logs
one line per pool at start (`pool started`, with the scale set ID and the runner bounds), the runner
lifecycle events of the scaler and the provisioner, and one line at shutdown.

## Failures and restarts

When the listener of a pool stops with an error, or the pool's scale set lookup or message session
creation fails, the controller logs a warning with the error and retries that pool after a delay. The
delay starts at 1 second, doubles at each consecutive failure up to 1 minute, and returns to 1 second
when the listener had been running for at least 5 minutes before it failed. The message session is
closed and created again at each retry; the pool keeps its runners across the restart.

A GitHub credential that is wrong or lacks a permission does not stop the controller: the first call
to GitHub fails and is retried with that delay, with the error in the logs.

## Runner lifetime

The controller stops a hung job by deleting its sandbox once the runner is older than the pool's
`jobTimeout`, counted from the creation of the sandbox or, when the runner has taken a job, from the
start of that job. An idle warm runner is replaced after `jobTimeout`. The sandbox's own time limit only
covers sandboxes that no controller watches.

## Signals and shutdown

On SIGINT or SIGTERM the controller stops the listeners, gives each pool up to 30 seconds to stop its
goroutines, closes the message sessions and exits with code 0. A second signal exits at once with
code 1, without cleanup.

Shutdown does not delete anything: runners stay registered, their sandboxes keep running until their
time limit deletes them, and the scale sets stay in place.

## Exit codes

| Code | Meaning |
|------|---------|
| 0 | Clean shutdown, or `--help` |
| 1 | Invalid configuration, missing credential, or a client that could not be created |
| 2 | Wrong command line |

## Known limits

- Runners left by a previous controller are not tracked by the new one: there is no adoption of
  existing runners yet. After a restart, idle runners and sandboxes of the previous process stay
  registered until their time limit deletes the sandbox, and the new controller does not count them.
- The scale set of a pool is looked up or created until that first succeeds, and not again. If it is
  deleted on GitHub while the controller runs, the pool retries every minute against the deleted
  scale set until the controller is restarted.
- One controller per scale set: two controllers running the same pool name are not supported.
- Starting a controller soon after another one stopped may find the previous message session still
  open on the service. This has not been tested; the retry with a delay is the expected recovery.
- No metrics, health endpoint or structured logging options yet.
- No end-to-end test of the command exists yet: it needs a GitHub repository where runners can be
  registered.
