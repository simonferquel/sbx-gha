# Quick start

This page takes you from nothing to a GitHub Actions job running on a sandbox runner, for **one
repository** and a **fine-grained personal access token**. That is the one setup that has been run
against the real services (a user-owned private repository, on one Docker account); organizations,
enterprises and GitHub Apps are described in the other pages and have not been exercised.

## Prerequisites

- A machine with `git`, `make` and Go 1.27.3. With `GOTOOLCHAIN=auto`, an older Go downloads that
  version by itself (see [development](development.md#toolchain)).
- Outbound HTTPS to GitHub and to the Docker cloud sandbox service. The controller needs no local
  Docker and accepts no inbound connection: it polls GitHub and calls the sandbox service. The optional
  HTTP endpoints listen on a local address only.
- A Docker account that can create cloud sandboxes, and a Docker personal access token for it. This
  was checked on one account only; which token scopes are needed is not verified.
- A GitHub repository you administer. GitHub recommends using self-hosted runners only with private
  repositories
  ([source](https://docs.github.com/en/actions/how-tos/manage-runners/self-hosted-runners/manage-access)).

## Build

```sh
git clone https://github.com/simonferquel/sbx-gha
cd sbx-gha
make build
bin/sbx-gha version
```

`make build` writes the binary to `bin/sbx-gha`. `version` prints `sbx-gha <version> (commit <sha>)`;
the version is the output of `git describe`, so on a clone without tags it is the short commit.

## Credentials

The controller reads its credentials from three environment variables, never from a flag or the
configuration file:

```sh
export SBX_GHA_DOCKER_USERNAME=<your Docker user name>
export SBX_GHA_DOCKER_PAT=<your Docker token>
export SBX_GHA_GITHUB_TOKEN=<your GitHub token>
```

Create the GitHub token as a fine-grained personal access token whose resource owner is the owner of
the repository, limited to that one repository, with the repository permissions **Administration
(read and write)** and **Actions (read and write)**. That is the combination that was observed to
work. Whether the controller needs Actions is not known: the permission was held together with
Administration. See [operations](operations.md#github-permissions) for the rest of what is known about
permissions.

## Configure

Save this as `sbx-gha.yaml`, replacing `<owner>/<repo>` with your repository:

```yaml
github:
  url: https://github.com/<owner>/<repo>

controller:
  listenAddress: 127.0.0.1:9090

pools:
  - name: sbx-quickstart
    kits:
      - docker.io/simonferquel/sbx-gha:runner-latest
    size: small
    minRunners: 0
    maxRunners: 2
```

- `name` is what workflows put in `runs-on`.
- `kits` lists exactly one workload kit: here the base runner kit, published as
  `docker.io/simonferquel/sbx-gha:runner-latest`. For reproducible runners use an immutable tag, see
  [kits](kits.md).
- `minRunners: 0` keeps no runner warm: a sandbox is created when a job arrives. `maxRunners` caps how
  many run at once.
- `listenAddress` turns on the HTTP endpoints. Leave it out to run without them.

Every field is in the [configuration reference](configuration.md). Check the file:

```sh
bin/sbx-gha config validate --config sbx-gha.yaml
```

```
sbx-gha.yaml: configuration is valid
```

An invalid file prints what is wrong and exits with code 1, for example
`pools[0].size: unknown size "huge", expected one of micro, small, medium, large, xl, xxl`.

## Run

```sh
bin/sbx-gha run --config sbx-gha.yaml
```

The controller runs until it receives SIGINT or SIGTERM. With a variable missing it exits with code 1
at once, naming each missing variable:

```
environment variable SBX_GHA_DOCKER_USERNAME is not set
environment variable SBX_GHA_DOCKER_PAT is not set
environment variable SBX_GHA_GITHUB_TOKEN is not set
```

Logs go to stderr, as `key=value` lines (`--log-format json` for JSON, `--log-level debug` for more).
A healthy start logs one line per pool, after the scale set was found or created on GitHub:

```
level=INFO msg="pool started" pool=sbx-quickstart scaleSetID=<id> minRunners=0 maxRunners=2
```

Nothing else is logged while no job is queued. If this line does not appear and
`pool listener stopped, restarting` repeats instead, the error at the end of that line says why; a
token GitHub rejects shows `Bad credentials`, and the retry delay doubles up to one minute. Wrong
Docker credentials are only noticed when the first runner starts, see
[operations](operations.md#a-job-stays-queued).

## Run a job

Add a workflow to the repository. `runs-on` is the pool name:

```yaml
name: Hello sandbox
on: workflow_dispatch
jobs:
  hello:
    runs-on: sbx-quickstart
    steps:
      - run: |
          echo "runner: $RUNNER_NAME"
          uname -a
```

Start it, from the Actions tab or with `gh workflow run`. Jobs with shell steps, `docker run`,
`docker build` and `sudo` have run on the base kit. Jobs that use actions (`uses:`) are being checked
and are not covered here.

While the job runs, the controller logs these lines, in this order (each line also starts with `time=`
and `level=`):

```
msg="runner started" runner=sbx-quickstart-<8 hex digits> sandbox=<sandbox id>
msg="runner started" pool=sbx-quickstart runner=sbx-quickstart-<8 hex digits> runnerID=<id>
msg="runner process exited" runner=sbx-quickstart-<8 hex digits> sandbox=<sandbox id> exit_code=0
msg="runner exited" pool=sbx-quickstart runner=sbx-quickstart-<8 hex digits> tookJob=true
```

The first line is the sandbox with the runner process started in it; the second is the pool registering
the runner. Creating a sandbox took about 17 seconds on a cold start in the one check made (see
[kits](kits.md#checked-on-a-cloud-sandbox)). After the job, the runner and its sandbox are gone: every
runner takes one job.

With `listenAddress` set, the controller also answers on that address:

```sh
curl 127.0.0.1:9090/healthz   # ok, as long as the process runs
curl 127.0.0.1:9090/readyz    # ok once every pool is listening, otherwise 503 and the pool names
curl 127.0.0.1:9090/metrics   # Prometheus text format, sbx_gha_* series
```

## Stop and restart

Press Ctrl-C or send SIGTERM. The controller logs `shutting down`, stops its listeners and exits with
code 0. It deletes nothing: warm runners, their sandboxes and the scale set stay. The next
`sbx-gha run` with the same configuration adopts the runners that are still running and logs
`runner adopted` for each. Adopting an idle runner was checked against the real services; a controller
that is killed instead of stopped was not. Details and limits: [operations](operations.md#signals-and-shutdown).

## Next

- [operations](operations.md): logs, metrics, running the controller as a service, known limits.
- [kits](kits.md): what is in the runner image, and how to build your own with extra tools.
- [configuration](configuration.md): every configuration field.
