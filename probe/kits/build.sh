#!/usr/bin/env bash
# Builds and pushes probe kits. Usage: build.sh <kit-dir-name>...
# Descriptor: kits/<name>/<name>.yaml (or $DESCRIPTOR_<name> override unused). Tag: probe-<name>.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
repo=${PROBE_KIT_REPO:-docker.io/simonferquel/sbx-gha}
platform=${PROBE_KIT_PLATFORM:-linux/amd64}
mkdir -p "${PROBE_OUT:-out}"
for kit in "$@"; do
  descriptor=$(ls "$here/$kit"/*.yaml | head -n 1)
  start=$(date +%s)
  if docker buildx build --builder kit-builder "$here/$kit" -f "$descriptor" \
      --platform "$platform" --provenance=mode=min --push \
      --metadata-file "/tmp/$kit-metadata.json" -t "$repo:probe-$kit" 2>"/tmp/$kit-build.log"; then
    digest=$(jq -r '."containerimage.digest"' "/tmp/$kit-metadata.json")
    echo "built $kit digest=$digest seconds=$(( $(date +%s) - start ))"
    echo "$kit $digest" >> "${PROBE_OUT:-out}/kit-digests.txt"
  else
    echo "BUILD FAILED $kit"; tail -n 30 "/tmp/$kit-build.log"
    echo "$kit FAILED" >> "${PROBE_OUT:-out}/kit-digests.txt"
  fi
done
