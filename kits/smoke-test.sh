#!/usr/bin/env bash
# Runs the checks the sbx-gha controller and CI jobs rely on against a runner
# image, using plain `docker run`. Usage: smoke-test.sh <image>
set -euo pipefail

image=${1:?usage: smoke-test.sh <image>}

docker run --rm --entrypoint bash "$image" -c '
set -euo pipefail

check() {
  local name=$1
  shift
  if "$@" >/dev/null; then
    echo "ok   $name"
  else
    echo "FAIL $name" >&2
    exit 1
  fi
}

expect_equal() {
  [ "$1" = "$2" ] || { echo "got [$1], want [$2]" >&2; return 1; }
}

runner_dir=/home/agent/actions-runner
kit_descriptor=/usr/share/sandbox/kit/runner/kit.yaml
declared_version=$(sed -n "s/^version: *\"\{0,1\}\([0-9.]*\).*/\1/p" "$kit_descriptor" | head -n 1) || true

check "user is agent"            expect_equal "$(id -un)" agent
check "uid is 1000"              expect_equal "$(id -u)" 1000
check "home is /home/agent"      expect_equal "$HOME" /home/agent
check "agent is in docker group" bash -c "id -nG | tr \" \" \"\\n\" | grep -qx docker"
check "run.sh is executable"     test -x "$runner_dir/run.sh"
check "runner dir is writable"   test -w "$runner_dir"
check "kit declares a runner version" test -n "$declared_version"
check "runner binary runs and matches the declared version" \
  expect_equal "$(cd "$runner_dir" && ./config.sh --version)" "$declared_version"
check "git"                      git --version
check "docker cli"               docker --version
check "docker engine binary"     dockerd --version
check "docker buildx"            docker buildx version
check "docker compose"           docker compose version
check "passwordless sudo"        sudo -n true
check "jq"                       jq --version
check "BASH_ENV file exists"     test -f "$BASH_ENV"
check "CA directory exists"      test -d /usr/local/share/ca-certificates
'

start_docker=$(docker image inspect --format '{{ index .Config.Labels "com.docker.sandboxes.start-docker" }}' "$image")
if [ "$start_docker" = true ]; then
  echo "ok   image carries the label that makes sbx start the Docker engine"
else
  echo "FAIL image carries the label that makes sbx start the Docker engine (got [$start_docker])" >&2
  exit 1
fi
