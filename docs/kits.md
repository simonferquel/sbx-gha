# Kits

sbx-gha runners run in Docker cloud sandboxes composed from
[sandbox kits](https://github.com/docker/sandbox-kit-spec): exactly one **workload** kit
(the root filesystem) plus any number of **mixin** kits. This repository ships two kits:

| Kit | Kind | Published tags |
|-----|------|----------------|
| `kits/runner` | workload | `docker.io/simonferquel/sbx-gha:runner-<version>-<short sha>`, `:runner-<version>`, `:runner-latest` |
| `kits/dockerd` | mixin | `docker.io/simonferquel/sbx-gha:dockerd-<version>-<short sha>`, `:dockerd-<version>`, `:dockerd-latest` |

Both live in one Docker Hub repository and are told apart by the tag prefix. The runner kit's
version is the GitHub Actions runner version it contains. The `dockerd` kit has its own version.

Each tag form has a different guarantee:

- `<kit>-<version>-<short sha>` is immutable: it names the build of that commit and is never moved.
- `<kit>-<version>` is moved to the latest validated build of that version.
- `<kit>-latest` is moved to the latest validated build.

A pool that needs reproducible sandboxes should reference the immutable tag or an image digest.

**The kits have not yet been exercised on real cloud sandboxes; this page will be updated when they are.**
They are built, validated with `kit-tck` and smoke-tested with plain `docker run` in CI.

## Base runner kit

`kits/runner` builds on `ubuntu:24.04` (pinned by digest) and contains:

- The user `agent` (uid 1000, home `/home/agent`), with passwordless `sudo`, in the `docker` group.
  Jobs commonly call `sudo apt-get`; the sandbox runs one job and is then deleted.
- The GitHub Actions runner, unpacked in `/home/agent/actions-runner` and owned by `agent`, with its
  operating system dependencies installed. The version and the sha256 of both tarballs (amd64 and
  arm64) are the defaults of the three `args` in `kits/runner/runner.yaml`, the only place to edit to
  bump the runner. The Dockerfile refuses to build when a checksum does not match.
- Docker Engine, the Docker CLI, Buildx and Compose from Docker's apt repository. The engine only
  runs when the [`dockerd` mixin](#the-dockerd-mixin) is part of the sandbox.
- `git`, `curl`, `jq`, `unzip`, `zip`, `tar`, `xz-utils`, `openssh-client`, `gnupg`, and the
  platform floor the sandbox runtime needs (`bash`, a CA store, the `BASH_ENV` file
  `/etc/sandbox-persistent.sh`, the `/usr/local/share/ca-certificates` directory the sandbox adds its
  proxy CA to). No language toolchains: those belong in your own kits.

### Contract with the controller

The kit does not start the runner and contains no registration secret. After creating the sandbox, the
controller runs `/home/agent/actions-runner/run.sh` as user `agent` through the sandbox process API,
with the just-in-time runner configuration in the environment variable `ACTIONS_RUNNER_INPUT_JITCONFIG`.
The runner picks up exactly one job and exits. Any kit you build to replace this one must keep that
path, that user and that behaviour.

### Declared capabilities

| Capability | Why |
|------------|-----|
| `sbx@1` | It is a workload for the sandbox runtime. |
| `long-running@1` (required) | The controller starts the runner with no interactive session attached, and the sandbox must not stop because of that. A runtime that cannot provide it refuses to create the sandbox. |
| `network-policy@1` with `runtime.allow: ["**"]` | CI jobs reach arbitrary hosts (package registries, GitHub, container registries), so the runtime policy allows all egress. The kit declares no install-time policy because it has no install hooks. Per the kit specification, a new allow entry is a widening that the runtime may require approval for. |

The kit does not declare `dockerd@1` and `privileged@1`: the Docker daemon is opt-in through the mixin.

The kit `provides` `sbx-gha-runner@<runner version>`. Because tags such as `runner-2.339.1` are not
plain versions, the version is stated explicitly rather than derived from the tag.

## The `dockerd` mixin

`kits/dockerd` is a declaration-only mixin. It declares `dockerd@1`, which asks the sandbox runtime to
start the Docker engine installed by the runner kit and to keep its storage private to the sandbox.
It `requires` `sbx-gha-runner` and `deb/docker-ce`, so it composes only with a workload that provides
both. Add it to the kit list of every pool whose jobs build or run containers.

A declaration-only mixin still has one layer: the published descriptor, staged under
`/usr/share/sandbox/kit/dockerd`.

## Customizing a pool

### Add mixin kits

A pool lists the runner kit (or your own workload) and any mixins. On the cloud sandbox service, as
described by the Sandboxes API, the layers of a mixin may hold only regular files under `/home/agent`,
without links. A mixin can therefore add files to the home directory, but it cannot install system
packages.

### Build your own workload kit

To install system packages, build a workload kit `FROM` the published runner image. A kit descriptor
is not inherited from its base image, so your descriptor restates the capabilities and the
`sbx-gha-runner` provide; keeping that provide lets the `dockerd` mixin compose with your kit.

`go-runner.yaml`:

```yaml
# syntax=docker/sandbox-kit:3.0.0-m.14
schemaVersion: "3"
kind: workload
displayName: Runner with Go
description: The sbx-gha base runner plus a Go toolchain.
version: "1.0.0"
provides:
  - sbx-gha-runner@2.339.1
capabilities:
  - type: com.docker.sandbox/sbx@1
  - type: com.docker.sandbox/long-running@1
  - type: com.docker.sandbox/network-policy@1
    config:
      runtime:
        allow:
          - "**"
```

`go-runner.dockerfile`:

```dockerfile
FROM docker.io/simonferquel/sbx-gha:runner-2.339.1
ARG GO_VERSION=1.26.0
ARG GO_SHA256_AMD64=<sha256 of go${GO_VERSION}.linux-amd64.tar.gz>
ARG GO_SHA256_ARM64=<sha256 of go${GO_VERSION}.linux-arm64.tar.gz>
ARG TARGETARCH
USER root
RUN set -eu; \
    case "$TARGETARCH" in amd64) sha="$GO_SHA256_AMD64" ;; arm64) sha="$GO_SHA256_ARM64" ;; esac; \
    curl -fsSL -o /tmp/go.tgz "https://go.dev/dl/go${GO_VERSION}.linux-${TARGETARCH}.tar.gz"; \
    echo "${sha}  /tmp/go.tgz" | sha256sum -c -; \
    tar -C /usr/local -xzf /tmp/go.tgz; \
    rm /tmp/go.tgz
ENV PATH=$PATH:/usr/local/go/bin
USER agent
```

`ENV PATH` is part of the image configuration, so the `PATH` change is not limited to bash. (Appending to
`/etc/sandbox-persistent.sh`, the `BASH_ENV` file, would only reach bash steps, not `sh` steps or JavaScript
actions.) Publish the result to a registry the sandbox service can pull from and list it in the pool
instead of the runner kit.

## Building and validating locally

You need Docker with Buildx and `kit-tck` (see [development.md](development.md#toolchain) for the
version and where to download it).

| Command | What it does |
|---------|--------------|
| `make kits` | Builds both kits with a `docker-container` builder and writes OCI layouts to `bin/kits/<kit>`. Set `KIT_PLATFORM=linux/arm64` to select a platform. |
| `make kits-validate` | Runs `kit-tck validate` on both layouts. |
| `make kits-smoke` | Loads the runner image and runs `kits/smoke-test.sh`: user and uid, the runner binary reporting the version the kit declares, `git`, `docker`, Buildx, Compose, `sudo -n true`. |

These targets are not part of `make verify`, because Docker is not available everywhere.

## Publishing

`.github/workflows/kits.yml` builds, validates and smoke-tests the kits on pull requests that touch
`kits/`, natively on amd64 and arm64. A further pull-request job builds both kits for both platforms
exactly as publishing does (arm64 under emulation) into OCI layouts without pushing, and validates
them, so a failure that only shows in a multi-platform build appears on the pull request.

On pushes to `main` that touch `kits/`, and on manual runs, the publish job uses the repository secrets
`DOCKERHUB_USERNAME` and `DOCKERHUB_TOKEN` and does, for each kit:

1. Pushes the multi-platform image under the immutable tag `<kit>-<version>-<short sha>`.
2. Runs `kit-tck validate` on the pushed digest.
3. Points `<kit>-<version>` and `<kit>-latest` at that same digest, without rebuilding, and validates the result.

The floating tags therefore never move to an image that failed validation. The publish job fails with an
error naming the missing secret when either is not set.

## Not yet verified

These can only be checked on a real cloud sandbox:

- Whether the runner's .NET and Node runtimes trust the sandbox's proxy CA.
- Whether the service grants `long-running@1`, `dockerd@1` and unrestricted egress.
- Whether processes the controller starts in the sandbox inherit the image's `ENV` (the Go example relies on it for `PATH`).
- Whether the service accepts the staged descriptor layer of the declaration-only mixin.
