#!/usr/bin/env bash
# Writes the appcast of a release: the feed in which the macOS app finds a new release.
#
# Usage: scripts/macos/appcast.sh <tag> <app archive> <out-dir>
#
#   <tag>          the tag of the release, such as v0.5.0
#   <app archive>  the notarized disk image of the release, such as dist/SRC.dmg
#   <out-dir>      the folder for appcast.xml, such as dist
#
# generate_appcast of Sparkle signs the archive with the private EdDSA key in the login
# keychain of this Mac, and writes appcast.xml with one item: this release, with the
# address of the archive as a release asset. Upload appcast.xml to the release with that
# name. The app reads the appcast of the newest release:
#
#   https://github.com/statik/site-reliability-clanker/releases/latest/download/appcast.xml
#
# docs/MACOS-RELEASE.md says how to make the key once. No key is read from the environment.
set -euo pipefail

REPO_URL="https://github.com/statik/site-reliability-clanker"
# The name of the key in the keychain. Sparkle's default name is shared by every app of the
# person; this name keeps the key of S.R.C. apart.
KEY_ACCOUNT="site-reliability-clanker"
# A keychain item whose access control asks for a confirmation waits forever when nobody
# is at the Mac. The commands that read the key stop after this time.
KEYCHAIN_TIMEOUT=60

fail() {
  echo "appcast: $*" >&2
  exit 1
}

if [ "$#" -ne 3 ]; then
  echo "usage: scripts/macos/appcast.sh <tag> <app archive> <out-dir>" >&2
  exit 2
fi
tag="$1"
archive="$2"
out_dir="$3"

[[ "$tag" =~ ^v([0-9]+\.[0-9]+\.[0-9]+)$ ]] ||
  fail "the tag '$tag' is not a release such as v0.5.0. The app compares the version in" \
    "the bundle, which is the tag without the v, and a test build has 0.0.0."
version="${BASH_REMATCH[1]}"
[ -f "$archive" ] || fail "the archive $archive does not exist. Run 'make dmg' first."
case "$archive" in
*.dmg | *.zip) ;;
*) fail "the archive $archive is not a .dmg or a .zip." ;;
esac

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
"$root/scripts/macos/sparkle-tools.sh"
tools="$root/build/macos/sparkle/bin"

# perl keeps the alarm through exec, so the command gets SIGALRM (exit 142) after the time.
# macOS has no timeout(1).
with_timeout() {
  perl -e 'alarm shift; exec @ARGV or exit 127' "$KEYCHAIN_TIMEOUT" "$@"
}

# The public key of the key in the keychain must be the key in the app, or no copy of the
# app accepts the update.
check_key() {
  local public rc=0 expected
  public="$(with_timeout "$tools/generate_keys" --account "$KEY_ACCOUNT" -p 2>/dev/null)" ||
    rc=$?
  if [ "$rc" -eq 142 ]; then
    fail "the keychain did not answer in $KEYCHAIN_TIMEOUT seconds. In Keychain Access, let" \
      "generate_keys and generate_appcast use the key of '$KEY_ACCOUNT' without a question."
  elif [ "$rc" -ne 0 ] || [ -z "$public" ]; then
    fail "the keychain of this Mac has no key of Sparkle with the name '$KEY_ACCOUNT'." \
      "See 'The key of the updates' in docs/MACOS-RELEASE.md."
  fi
  expected="$(plutil -extract SUPublicEDKey raw -o - "$root/macos/Info.plist")"
  [ "$public" = "$expected" ] ||
    fail "the key '$KEY_ACCOUNT' in the keychain is not the key in macos/Info.plist" \
      "(SUPublicEDKey). The app would refuse the update."
}

# generate_appcast reads every archive in its folder and moves older ones away, so the
# archive goes alone into a new folder.
write_appcast() {
  local stage="$1" feed="$1/appcast.xml" name rc=0
  name="$(basename "$archive")"
  cp "$archive" "$stage/$name"
  with_timeout "$tools/generate_appcast" --account "$KEY_ACCOUNT" \
    --download-url-prefix "$REPO_URL/releases/download/$tag/" \
    --full-release-notes-url "$REPO_URL/releases/tag/$tag" \
    --link "$REPO_URL/releases/latest" \
    "$stage" || rc=$?
  if [ "$rc" -eq 142 ]; then
    fail "generate_appcast did not end in $KEYCHAIN_TIMEOUT seconds. The keychain probably" \
      "asks for a confirmation to use the key '$KEY_ACCOUNT'. In Keychain Access, let" \
      "generate_appcast use it without a question."
  elif [ "$rc" -ne 0 ]; then
    fail "generate_appcast ended with the status $rc and wrote no appcast."
  fi
  [ -f "$feed" ] || fail "generate_appcast wrote no $feed."
  for want in "sparkle:edSignature=" "<sparkle:shortVersionString>$version<" \
    "url=\"$REPO_URL/releases/download/$tag/$name\""; do
    grep -F -q "$want" "$feed" || fail "the appcast has no '$want'. See $feed."
  done
  mkdir -p "$out_dir"
  cp "$feed" "$out_dir/appcast.xml"
}

check_key
stage="$(mktemp -d "${TMPDIR:-/tmp}/src-appcast.XXXXXX")"
trap 'trash "$stage"' EXIT
write_appcast "$stage"
echo "appcast: wrote $out_dir/appcast.xml for $tag. Upload it to the release as appcast.xml."
