#!/usr/bin/env bash
# Builds and pushes probe kits. Usage: build.sh <dir>[/<stem>]...
# The descriptor is kits/<dir>/<stem>.yaml (stem defaults to dir); the tag is probe-<stem>.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
repo=${PROBE_KIT_REPO:-docker.io/simonferquel/sbx-gha}
platform=${PROBE_KIT_PLATFORM:-linux/amd64}
out=${PROBE_OUT:-out}
mkdir -p "$out"
for spec in "$@"; do
  dir=${spec%%/*}
  stem=${spec#*/}
  [ "$stem" = "$spec" ] && stem=$dir
  start=$(date +%s)
  provenance=mode=min
  case "$stem" in *-np) provenance=false;; esac
  if docker buildx build --builder kit-builder "$here/$dir" -f "$here/$dir/$stem.yaml" \
      --platform "$platform" --provenance=$provenance --push \
      --metadata-file "/tmp/$stem-metadata.json" -t "$repo:probe-$stem" 2>"/tmp/$stem-build.log"; then
    digest=$(jq -r '."containerimage.digest"' "/tmp/$stem-metadata.json")
    echo "built $stem digest=$digest seconds=$(( $(date +%s) - start ))"
    echo "$stem $digest $(( $(date +%s) - start ))s" >> "$out/kit-digests.txt"
  else
    echo "BUILD FAILED $stem"; tail -n 30 "/tmp/$stem-build.log"
    echo "$stem FAILED" >> "$out/kit-digests.txt"
    cp "/tmp/$stem-build.log" "$out/kit-build-$stem.log"
  fi
done
