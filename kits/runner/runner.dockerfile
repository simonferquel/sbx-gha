# syntax=docker/dockerfile:1
FROM ubuntu:24.04@sha256:b70dd3c4c01054b2d52f59986b17a9b070612a0a8eee1bc8a8dde885bd120e18

RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      bash ca-certificates curl git iproute2 iptables procps sudo \
      jq unzip zip tar xz-utils openssh-client gnupg \
 && install -m 0755 -d /etc/apt/keyrings \
 && curl -fsSL https://download.docker.com/linux/ubuntu/gpg \
      -o /etc/apt/keyrings/docker.asc \
 && chmod 0644 /etc/apt/keyrings/docker.asc \
 && printf 'deb [arch=%s signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu noble stable\n' \
      "$(dpkg --print-architecture)" > /etc/apt/sources.list.d/docker.list \
 && apt-get update \
 && apt-get install -y --no-install-recommends \
      docker-ce docker-ce-cli containerd.io \
      docker-buildx-plugin docker-compose-plugin \
 && rm -rf /var/lib/apt/lists/*

# Ubuntu already reserves uid/gid 1000; rename that account rather than
# creating a second user with another home.
RUN usermod --login agent --home /home/agent --move-home ubuntu \
 && groupmod --new-name agent ubuntu \
 && usermod --shell /bin/bash --append --groups docker,sudo agent \
 && printf 'agent ALL=(ALL) NOPASSWD:ALL\n' > /etc/sudoers.d/agent \
 && chmod 0440 /etc/sudoers.d/agent \
 && mkdir -p /usr/local/share/ca-certificates \
 && touch /etc/sandbox-persistent.sh \
 && printf '. /etc/sandbox-persistent.sh\n' > /etc/profile.d/sandbox-persistent.sh

ARG TARGETARCH
ARG RUNNER_VERSION
ARG RUNNER_SHA256_AMD64
ARG RUNNER_SHA256_ARM64
RUN set -eu; \
    test -n "$RUNNER_VERSION" -a -n "$RUNNER_SHA256_AMD64" -a -n "$RUNNER_SHA256_ARM64"; \
    case "$TARGETARCH" in \
      amd64) runner_arch=x64; runner_sha256="$RUNNER_SHA256_AMD64" ;; \
      arm64) runner_arch=arm64; runner_sha256="$RUNNER_SHA256_ARM64" ;; \
      *) echo "unsupported architecture: $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    tarball="actions-runner-linux-${runner_arch}-${RUNNER_VERSION}.tar.gz"; \
    curl -fsSL -o "/tmp/${tarball}" \
      "https://github.com/actions/runner/releases/download/v${RUNNER_VERSION}/${tarball}"; \
    echo "${runner_sha256}  /tmp/${tarball}" | sha256sum -c -; \
    install -d -o agent -g agent /home/agent/actions-runner; \
    tar -xzf "/tmp/${tarball}" -C /home/agent/actions-runner; \
    rm "/tmp/${tarball}"; \
    apt-get update; \
    /home/agent/actions-runner/bin/installdependencies.sh; \
    rm -rf /var/lib/apt/lists/*; \
    chown -R agent:agent /home/agent

# sbx 0.57.0 starts the Docker engine only for a workload image with this label, see docs/kits.md.
LABEL com.docker.sandboxes.start-docker="true"
ENV BASH_ENV=/etc/sandbox-persistent.sh
USER agent
WORKDIR /home/agent
ENTRYPOINT ["bash"]
CMD ["-l"]
