#!/usr/bin/env bash
# Publishes a release that `make dmg VERSION=<tag> RELEASE_IMAGES=dist/images.json` built:
# it checks that dist/release.json is the manifest of the tag and that each binary in dist
# and the disk images of the core have the SHA-256 of the manifest, writes the Sparkle
# appcast with scripts/macos/appcast.sh,
# and uploads the assets to the GitHub release of the tag with gh. The release is a
# draft until every asset is there, so that releases/latest never names a release without
# its assets. A second run for the same tag replaces the assets.
#
# Usage: scripts/release/publish.sh <tag>
set -euo pipefail

if [ "$#" -ne 1 ]; then
  echo "usage: scripts/release/publish.sh <tag>" >&2
  exit 2
fi
tag="$1"
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$root"

fail() {
  echo "publish: $*" >&2
  exit 1
}

for name in gh jq shasum; do
  command -v "$name" >/dev/null || fail "the program '$name' is not installed."
done
binaries=(clanker-darwin-arm64 clanker-darwin-amd64 clanker-linux-arm64 clanker-linux-amd64)
# The disk images of the core, and the keys of their entries in the manifest.
images=(clanker-core-arm64.img.gz clanker-core-gcp-arm64.tar.gz clanker-core-gcp-amd64.tar.gz)
image_keys=(core_image core_image_gcp core_image_gcp_amd64)
for name in "${binaries[@]}" "${images[@]}" checksums.txt release.json SRC.dmg; do
  [ -f "dist/$name" ] || fail "dist/$name is missing. Run 'make dmg VERSION=$tag" \
    "RELEASE_IMAGES=dist/images.json' first."
done

# The binaries must be those of the manifest: a later build without RELEASE_IMAGES leaves a
# dist/release.json that no longer matches them.
version="$(jq -r '.version' dist/release.json)"
[ "$version" = "$tag" ] || fail "dist/release.json is the manifest of '$version', not of $tag."
# The images and the binaries come from one commit: the runner and the core have no
# protocol version.
commit="$(jq -r '.commit' dist/release.json)"
[ "$commit" = "$(git rev-parse HEAD)" ] || fail "dist/release.json is of the commit $commit," \
  "and the checkout is at $(git rev-parse HEAD)."
for name in "${binaries[@]}"; do
  want="$(jq -r --arg name "$name" '.binaries[$name] // ""' dist/release.json)"
  got="$(shasum -a 256 "dist/$name" | cut -d ' ' -f 1)"
  [ "$want" = "$got" ] || fail "dist/$name is not the binary of dist/release.json. Run" \
    "'make dmg VERSION=$tag RELEASE_IMAGES=dist/images.json' again."
done
# The installer checks the SHA-256 and the size of a disk image of the core against the
# manifest that the binaries carry: on AWS while it streams the image into an EBS snapshot,
# on Google Cloud before it uploads the image to a bucket.
for index in "${!images[@]}"; do
  image="${images[$index]}"
  want="$(jq -r --arg key "${image_keys[$index]}" \
    '"\(.[$key].sha256 // "") \(.[$key].size // "")"' dist/release.json)"
  size="$(wc -c <"dist/${image}" | tr -d ' ')"
  got="$(shasum -a 256 "dist/${image}" | cut -d ' ' -f 1) ${size}"
  [ "$want" = "$got" ] || fail "dist/${image} is not the disk image of dist/release.json." \
    "Run 'make dmg VERSION=$tag RELEASE_IMAGES=dist/images.json' again."
done
(cd dist && shasum -a 256 -c checksums.txt >/dev/null) || fail "dist/checksums.txt does not" \
  "match the files in dist."

assets=()
for name in "${binaries[@]}" "${images[@]}" checksums.txt release.json SRC.dmg; do
  assets+=("dist/$name")
done
# A tag with a suffix such as v0.5.0-rc.1 is a prerelease: never the latest release, and
# not in the feed of the update function of the app (#260), which takes vX.Y.Z only.
kind=()
if [[ "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  scripts/macos/appcast.sh "$tag" dist/SRC.dmg dist
  assets+=(dist/appcast.xml)
else
  kind=(--prerelease)
fi

if ! gh release view "$tag" >/dev/null 2>&1; then
  gh release create "$tag" --verify-tag --draft --generate-notes --title "$tag" \
    ${kind[@]+"${kind[@]}"}
fi
gh release upload "$tag" --clobber "${assets[@]}"
gh release edit "$tag" --draft=false
echo "publish: published $tag with ${#assets[@]} assets"
