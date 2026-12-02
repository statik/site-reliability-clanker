#!/usr/bin/env bash
# Puts Sparkle, the update framework of the macOS app, into build/macos/sparkle:
#
#   build/macos/sparkle/Sparkle.xcframework  the framework that the app links and embeds
#   build/macos/sparkle/bin/                 generate_keys, sign_update, generate_appcast
#
# Usage: scripts/macos/sparkle-tools.sh
#
# The archive is the "Swift Package Manager" asset of the release, because it has both the
# XCFramework and the tools. The script checks the archive against a pinned SHA-256 on each
# run, so a copy from an earlier run is trusted no more than a new download. Nothing of it
# goes into git. GitHub shows the digest of the asset, so the pin can be checked without a
# download:
#
#   gh api repos/sparkle-project/Sparkle/releases/tags/2.10.1 --jq '.assets[].digest'
set -euo pipefail

version="2.10.1"
archive="Sparkle-for-Swift-Package-Manager.zip"
sha256="4c2e48a3e50ebcc2c88a58a4c7264a1a99c3c31857ce754357afb9cdb323022a"
url="https://github.com/sparkle-project/Sparkle/releases/download/$version/$archive"

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
dir="$root/build/macos/sparkle"
zip="$dir/$archive"
stamp="$dir/.sha256"

fail() {
  echo "sparkle-tools: $*" >&2
  exit 1
}

# Removes a file or a folder of an earlier run. The files go to the Trash.
discard() {
  if [ -e "$1" ]; then
    trash "$1"
  fi
}

verified() {
  [ -f "$zip" ] && printf '%s  %s\n' "$sha256" "$zip" | shasum -a 256 -c --status -
}

if [ -f "$stamp" ] && [ "$(cat "$stamp")" = "$sha256" ] &&
  [ -d "$dir/Sparkle.xcframework" ] && [ -x "$dir/bin/generate_appcast" ]; then
  exit 0
fi

command -v trash >/dev/null || fail "the program 'trash' is not installed."
mkdir -p "$dir"
if ! verified; then
  echo "sparkle-tools: downloading Sparkle $version"
  curl -fsSL -o "$zip" "$url"
  verified || fail "$zip does not have the pinned SHA-256 $sha256. It is not the" \
    "release of Sparkle $version that the app was tested with. Remove the file and run" \
    "the script again."
fi

# The stamp comes last, so a run that stops halfway leaves nothing to believe.
discard "$stamp"
unpacked="$dir/unpacked"
discard "$unpacked"
mkdir -p "$unpacked"
unzip -qq "$zip" -d "$unpacked"
discard "$dir/Sparkle.xcframework"
discard "$dir/bin"
mv "$unpacked/Sparkle.xcframework" "$dir/Sparkle.xcframework"
mv "$unpacked/bin" "$dir/bin"
discard "$unpacked"
echo "$sha256" >"$stamp"
echo "sparkle-tools: Sparkle $version is in $dir"
