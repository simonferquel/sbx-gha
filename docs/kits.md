# Kits

sbx-gha runners run in Docker sandboxes, cloud or [local](#on-local-sandboxes), composed from
[sandbox kits](https://github.com/docker/sandbox-kit-spec): exactly one **workload** kit
(the root filesystem) plus any number of **mixin** kits. This repository ships one kit, the base
runner workload kit in `kits/runner`.

It is published to the Docker Hub repository `docker.io/simonferquel/sbx-gha`. Tags start with the kit
name (`runner-`) so that other kits can share the repository later; each form has a different guarantee:

- `runner-<version>-<short sha>` is immutable: `<version>` is the GitHub Actions runner version the kit
  contains, and `<short sha>` is the first seven characters of the commit it was built from. It is never moved.
- `runner-<version>` is moved to the latest validated build of that runner version.
- `runner-latest` is moved to the latest validated build.

A pool that needs reproducible sandboxes should reference the immutable tag or an image digest.

**The kit has been exercised on a real cloud sandbox only as far as listed in
[Checked on a cloud sandbox](#checked-on-a-cloud-sandbox): jobs ran on it through the
[end-to-end test](development.md#end-to-end-test), the first time on 2026-12-17.**

## Base runner kit

`kits/runner` builds on `ubuntu:24.04` (pinned by digest) and contains:

- The user `agent` (uid 1000, home `/home/agent`), with passwordless `sudo`, in the `docker` group.
  Jobs commonly call `sudo apt-get`; the sandbox runs one job and is then deleted.
- The GitHub Actions runner, unpacked in `/home/agent/actions-runner` and owned by `agent`, with its
  operating system dependencies installed. The version and the sha256 of both tarballs (amd64 and
  arm64) are the defaults of the three `args` in `kits/runner/runner.yaml`, the only place to edit to
  bump the runner. The Dockerfile refuses to build when a checksum does not match.
- Docker Engine, the Docker CLI, Buildx and Compose from Docker's apt repository.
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
| `long-running@1` (required) | The controller starts the runner with no interactive session attached, and the sandbox must not stop because of that. |
| `network-policy@1` with `runtime.allow: ["**"]` | CI jobs reach arbitrary hosts (package registries, GitHub, container registries), so the runtime policy allows all egress. The kit declares no install-time policy because it has no install hooks. Per the kit specification, a new allow entry is a widening that the runtime may require approval for. |
| `dockerd@1` (optional) | Asks a runtime that supports it to start and manage the Docker engine. Never declare it as required: the cloud sandbox service refuses a kit that requires it, see below. |

## Customizing a pool

### Add mixin kits

A pool lists the runner kit (or your own workload) and any mixins. The Sandboxes API description says
that on the cloud sandbox service the layers of a mixin may hold only regular files under `/home/agent`,
without links. In practice, see below, more was accepted.

Two kits from the same Docker Hub repository did not compose on the cloud sandbox service when this was
checked, so publish each custom mixin in its own repository, not in `simonferquel/sbx-gha`.

### Build your own workload kit

To install system packages, build a workload kit `FROM` the published runner image. A kit descriptor
is not inherited from its base image, so your descriptor restates the capabilities.

`go-runner.yaml`:

```yaml
# syntax=docker/sandbox-kit:3.0.0-m.14
schemaVersion: "3"
kind: workload
displayName: Runner with Go
description: The sbx-gha base runner plus a Go toolchain.
version: "1.0.0"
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

### Build and push it

Publish custom kits in your own Docker Hub repository, not in `simonferquel/sbx-gha`. The command is the build of the
Makefile `kits` target for your descriptor, with `--push` and a registry tag instead of an OCI layout, as the
[publish workflow](#publishing) pushes the runner kit. The workflow also passes `--provenance=mode=min` and
`--metadata-file`, to read the pushed digest; you do not need them. Run the command in the directory that
holds `go-runner.yaml` and `go-runner.dockerfile`: the build reads the Dockerfile next to the descriptor,
named after it. Log in first with `docker login`.

```sh
docker buildx create --name kit-builder --driver docker-container --bootstrap   # once
docker buildx build --builder kit-builder . -f go-runner.yaml \
  --platform linux/amd64,linux/arm64 \
  --build-arg GO_SHA256_AMD64=<sha256 of the amd64 Go tarball> \
  --build-arg GO_SHA256_ARM64=<sha256 of the arm64 Go tarball> \
  -t docker.io/<you>/<repository>:<tag> --push
```

The checksums are on [go.dev/dl](https://go.dev/dl/). Building for an architecture other than the host's needs
QEMU emulation (binfmt) on the host; the publish workflow sets it up with `docker/setup-qemu-action`. `--platform`
may also name a single platform, the host's for instance. To build without pushing, replace `--push` with
`--output type=oci,dest=<directory>,tar=false` (keeping `-t`), and validate the result with `kit-tck validate --layout <directory> <tag>`
as [below](#building-and-validating-locally) does for the runner kit. On 2026-12-18 this example built for
`linux/amd64` this way, with the Go 1.26.0 checksum from go.dev; the push, the arm64 build and the validation
were not run.

## Checked on a cloud sandbox

These are observations from 2026-12-17 against one Docker cloud account, not guarantees:

- The runner kit alone was accepted and a sandbox was created from it in about 17 seconds on a cold start.
  Inside it, the user was `agent` (uid 1000) with passwordless `sudo`, `/home/agent/actions-runner` was
  present, `config.sh --version` and `run.sh --version` reported 2.339.1, the bundled Node runtime reached
  HTTPS hosts, the Docker client and server both answered with version 29.10.2, and `github.com` and the
  GitHub Actions service hosts were reachable.
- Real jobs ran on the kit, observed on 2026-12-17 on one Docker cloud account by the
  [end-to-end test](development.md#end-to-end-test): a runner started by the controller registered with the
  scale set, took a job and reported its result, and the sandbox was deleted afterwards. The details below were
  read in the logs of the job in the private test repository (the public CI log shows them only when a job fails):
  in the job the user was `agent` in the groups `sudo` and `docker`, `docker run --rm hello-world` pulled and ran the image,
  `docker build` of a two-line Dockerfile (`FROM busybox`, `RUN echo built`) succeeded, and `sudo -n true`
  succeeded. Two jobs dispatched at the same time ran on two runners in two sandboxes. On 2026-12-18 a job also ran on a runner
  that a second controller had adopted from the first one, which had been stopped.
- Actions ran on the kit, observed on 2026-12-18 on one Docker cloud account by the
  [end-to-end test](development.md#end-to-end-test), which requires each step below to conclude `success`:
  `actions/checkout` of the private test repository with the job's `GITHUB_TOKEN`, `actions/setup-go` (a Go
  version downloaded into the tool cache, then `go version`), `actions/cache` (and its post step), `actions/upload-artifact`
  and a container action (`docker://alpine`, pinned by digest). In that run, which the test does not assert, the test repository
  listed the uploaded artifact and the saved cache entry afterwards.
- Docker works in the runner kit without any extra kit. A kit that declares `dockerd@1` as required is
  refused at creation with `KIT_ADMISSION_REJECTED`; declared as optional, or not declared, it is accepted.
  Never declare it as required.
- Two kits from the same Docker Hub repository were refused as a composition (a workload with a mixin, and
  two mixins), with a generic "must refer to valid published V3 workload and mixin OCI kits" error. The same
  mixins composed with a workload from another repository. The cause is unknown. Publish each custom mixin
  in its own repository, or build a custom workload `FROM` the runner image.
- Mixins with files outside `/home/agent`, symlinks, root install hooks and image `ENV` were accepted and
  took effect, although the API description says mixin layers may hold only regular files under `/home/agent`.
- The `**` egress rule and `long-running@1` were accepted. That account's default network policy is open,
  so behaviour on an account with a restrictive policy, where the rule may need approval, is not verified.

## On local sandboxes

With `sandboxes.deployment: local`, the sandbox daemon of the controller's machine pulls the kits. It accepts only
OCI references to version 3 kits; a bare `docker.io/...` reference works. It pulls only from the sources of its
`kit.allowedSources` setting, which defaults to `docker.io/` and `dhi.io/`, and with its own `sbx login`: the controller
gives it no credential. See [local sandboxes](operations.md#local-sandboxes).

## Not yet verified

- The base runner kit on a local sandbox daemon: nothing in this repository ran it there.
- Architectures other than amd64.
- Whether the bundled Node runtime of the runner trusts a proxy CA on an account that intercepts TLS (a restrictive
  network policy): the JavaScript actions of the end-to-end job made HTTPS requests successfully, but on an account whose
  network policy is open and where no TLS interception was observed.
- Job-level `container:`, `services:`, composite and reusable workflows, a cache restored by a later run,
  and long jobs: the end-to-end job does not use them.
- Whether processes the controller starts in the sandbox inherit the image's `ENV` (the Go example relies on it for `PATH`).

## Building and validating locally

You need Docker with Buildx and `kit-tck` (see [development.md](development.md#toolchain) for the
version and where to download it).

| Command | What it does |
|---------|--------------|
| `make kits` | Builds the kit with a `docker-container` builder and writes an OCI layout to `bin/kits/runner`. Set `KIT_PLATFORM=linux/arm64` to select a platform. |
| `make kits-validate` | Runs `kit-tck validate` on the layout. |
| `make kits-smoke` | Loads the runner image and runs `kits/smoke-test.sh`: user and uid, the runner binary reporting the version the kit declares, `git`, `docker`, the engine binary, Buildx, Compose, `sudo -n true`. |

These targets are not part of `make verify`, because Docker is not available everywhere.

## Publishing

The kit is published: `runner-latest`, `runner-2.339.1` and an immutable `runner-2.339.1-<short sha>` exist on
Docker Hub (`runner-latest` and `runner-2.339.1` point to the same image index; checked on 2026-12-18 with `docker buildx imagetools inspect` and the Docker Hub tag list),
and the [end-to-end test](development.md#end-to-end-test) runs its jobs on `runner-latest`.

`.github/workflows/kits.yml` builds, validates and smoke-tests the kit on pull requests that touch
`kits/`, natively on amd64 and arm64. A further pull-request job builds the kit for both platforms
exactly as publishing does (arm64 under emulation) into an OCI layout without pushing, and validates
it, so a failure that only shows in a multi-platform build appears on the pull request.

On pushes to `main` that touch `kits/`, and on manual runs, the publish job uses the repository secrets
`DOCKERHUB_USERNAME` and `DOCKERHUB_TOKEN` and:

1. Pushes the multi-platform image under the immutable tag `runner-<version>-<short sha>`.
2. Runs `kit-tck validate` on the pushed digest.
3. Points `runner-<version>` and `runner-latest` at that same digest, without rebuilding, and validates the result.

The floating tags therefore never move to an image that failed validation. The publish job fails with an
error naming the missing secret when either is not set.
