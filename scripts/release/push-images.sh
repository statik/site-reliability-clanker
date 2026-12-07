#!/usr/bin/env bash
# Builds the runner image for linux/arm64 and linux/amd64 and the images of each application
# pack in apps/ for linux/arm64, pushes them to a registry, and writes the digest of each
# image, as the registry reports it after the push, to a JSON file. scripts/release/manifest
# reads that file.
# `make release-images` runs this script; a local registry is enough to test it:
#
#   docker run -d -p 5000:5000 registry:3
#   make bundle
#   scripts/release/push-images.sh localhost:5000/src v0.0.1 dist/images.json
#
# Usage: scripts/release/push-images.sh <registry> <version> <out.json>
set -euo pipefail

platform=linux/arm64
# Fargate runs the arm64 image of the runner and Cloud Run the amd64 image. The digest of the
# runner in the manifest is the digest of the index.
runner_platforms=linux/arm64,linux/amd64
source_url=https://github.com/statik/site-reliability-clanker

if [ "$#" -ne 3 ]; then
  echo "usage: scripts/release/push-images.sh <registry> <version> <out.json>" >&2
  exit 2
fi
registry="${1%/}"
version="$2"
out="$3"
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$root"

fail() {
  echo "push-images: $*" >&2
  exit 1
}

for name in docker jq; do
  command -v "$name" >/dev/null || fail "the program '$name' is not installed."
done
[ -f internal/bundle/bundle.tar.gz ] ||
  fail "internal/bundle/bundle.tar.gz is missing: run 'make bundle' first."

# digest_of prints the digest of the manifest or the index that the registry holds for an
# image, never the ID of a local image.
digest_of() {
  local digest
  digest="$(docker buildx imagetools inspect "$1" --format '{{.Manifest.Digest}}')"
  [[ "$digest" =~ ^sha256:[0-9a-f]{64}$ ]] || fail "the registry gives $1 the digest '$digest'."
  echo "$digest"
}

# image_json prints one image of the manifest: its repository, its tag and its digest.
image_json() {
  jq -n --arg repository "$1" --arg tag "$2" --arg digest "$3" \
    '{repository: $repository, tag: $tag, digest: $digest}'
}

push_runner() {
  local image="$registry/runner:$version"
  echo "==> $image" >&2
  docker buildx build --platform "$runner_platforms" --build-arg "VERSION=$version" \
    --label "org.opencontainers.image.source=$source_url" \
    --label "org.opencontainers.image.version=$version" \
    --file build/runner/Dockerfile --tag "$image" --push . >&2
  image_json "$registry/runner" "$version" "$(digest_of "$image")"
}

# push_pack runs the build program of a pack, which pushes <registry>/<name>:<tag> for each
# release of the application, and prints the images of the tags that `docker push` reported
# in its output. The digest of each image comes from the registry and must be the one that
# the push reported.
push_pack() {
  local dir="$1" name build tag pushed digest output images=()
  name="$(jq -r '.name' "$dir/pack.json")"
  build="$(jq -r '.deploy.build // ""' "$dir/pack.json")"
  if [ -z "$build" ]; then
    echo "==> $name has no build program: its images are in a registry already" >&2
    return
  fi
  echo "==> $name: $dir/$build --platform $platform $registry" >&2
  output="$(mktemp)"
  "$dir/$build" --platform "$platform" "$registry" | tee "$output" >&2
  while read -r tag pushed; do
    digest="$(digest_of "$registry/$name:$tag")"
    [ "$digest" = "$pushed" ] ||
      fail "$registry/$name:$tag is $digest in the registry, and the push reported $pushed."
    images+=("$(image_json "$registry/$name" "$tag" "$digest")")
  done < <(sed -nE 's/^([A-Za-z0-9_][A-Za-z0-9_.-]*): digest: (sha256:[0-9a-f]{64}) .*/\1 \2/p' \
    "$output")
  rm -f "$output"
  [ "${#images[@]}" -gt 0 ] || fail "the build program of $name pushed no image to $registry/$name."
  printf '%s\n' "${images[@]}" | jq -s --arg name "$name" '{($name): .}'
}

runner="$(push_runner)"
applications='{}'
for dir in apps/*/; do
  dir="${dir%/}"
  pack="$(push_pack "$dir")"
  if [ -n "$pack" ]; then
    applications="$(jq -n --argjson all "$applications" --argjson one "$pack" '$all + $one')"
  fi
done
mkdir -p "$(dirname "$out")"
jq -n --argjson runner "$runner" --argjson applications "$applications" \
  '{runner: $runner, applications: $applications}' >"$out"
echo "push-images: wrote $out" >&2
