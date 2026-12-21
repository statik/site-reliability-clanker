#!/usr/bin/env bash
# The checks that a change must pass before it is done. The parts run at the same time, and
# one line for each part says if it passed. CI also runs the slow checks (.github/workflows).
#
# The store tests need PostgreSQL. They use CLANKER_TEST_DATABASE_URL if it is set.
# Otherwise they start a container with Docker (internal/store/storetest).
#
# When all parts pass, the script records the tree that it checked, and
# `scripts/check.sh --passed` tells if the current tree is that tree. That mode runs no code
# of the project: a hook runs outside the sandbox of Claude Code.
#
# Usage: scripts/check.sh [--passed]
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

work="$(mktemp -d)"
trap 'rm -r "${work}"' EXIT
stamp="$(git rev-parse --git-path check-passed)"

# The identifier of the files as they are now, with changes that are not committed.
tree() {
  cp "$(git rev-parse --git-path index)" "${work}/index"
  GIT_INDEX_FILE="${work}/index" git add --all
  GIT_INDEX_FILE="${work}/index" git write-tree
}

if [ "${1:-}" = "--passed" ]; then
  [ -f "${stamp}" ] && [ "$(cat "${stamp}")" = "$(tree)" ]
  exit
fi

check_format() {
  local files
  files="$(gofmt -l cmd internal scripts apps/paperboat)"
  if [ -n "${files}" ]; then
    echo "gofmt must format these files:"
    echo "${files}"
    return 1
  fi
  tofu fmt -check -recursive platform
  tofu fmt -check -recursive internal/setup/stack
}

# Runs the tests of one package in several processes, because each of them waits a lot.
# Go keeps the result of each process while the package and what it imports do not change.
test_in_shards() {
  local package="$1" count="$2" names shard
  names="$(go test -short -list . "${package}" | grep -E '^(Test|Fuzz|Example)')"
  for ((shard = 0; shard < count; shard++)); do
    run_in_background go test -short "${package}" -run \
      "^($(awk -v n="${count}" -v i="${shard}" 'NR % n == i' <<<"${names}" | paste -sd '|' -))\$"
  done
}

run_in_background() {
  "$@" &
  children+=("$!")
}

check_go() {
  local children=() child result=0 module slow=(internal/setup cmd/clanker)
  module="$(go list -m)"
  run_in_background make lint-core
  run_in_background go vet ./...
  # shellcheck disable=SC2046 # one argument for each package
  run_in_background go test -short \
    $(go list ./... | grep -vxF "$(printf "${module}/%s\n" "${slow[@]}")")
  test_in_shards ./internal/setup 4
  test_in_shards ./cmd/clanker 3
  for child in "${children[@]}"; do
    wait "${child}" || result=1
  done
  return "${result}"
}

check_paperboat() {
  cd apps/paperboat
  go vet ./...
  go test ./...
}

check_policy() {
  opa check runbooks/policy
  opa test runbooks/policy
}

check_scripts() {
  # SC2337 is new in ShellCheck 0.12: older scripts here have it, and CI has no such version.
  shellcheck --exclude=SC2337 scripts/*.sh scripts/*/*.sh packs/*/runbooks/*.sh packs/*/host/*.sh
  shfmt -i 2 -d scripts packs/*/runbooks/*.sh packs/*/host/*.sh
}

check_web() {
  cd web
  pnpm install --frozen-lockfile
  pnpm lint
  pnpm exec tsc --noEmit
  pnpm test
}

check_evals() {
  cd evals
  uv sync --locked
  uv run ruff check
  uv run ruff format --check
  uv run ty check
  uv run pytest -q
}

check_site() {
  cd site
  node build.mjs --check
}

parts=(format go paperboat policy scripts web evals site)
before="$(tree)"
pids=()
for part in "${parts[@]}"; do
  (
    set -e
    SECONDS=0
    trap 'echo "${SECONDS}" >"${work}/${part}.time"' EXIT
    "check_${part}"
  ) >"${work}/${part}.log" 2>&1 </dev/null &
  pids+=("$!")
done

failed=()
for i in "${!parts[@]}"; do
  part="${parts[$i]}"
  result=ok
  wait "${pids[$i]}" || result=FAILED
  echo "${part}: ${result} ($(cat "${work}/${part}.time") s)"
  [ "${result}" = ok ] || failed+=("${part}")
done

if [ "${#failed[@]}" -gt 0 ]; then
  for part in "${failed[@]}"; do
    echo "--- ${part}"
    tail -n 40 "${work}/${part}.log"
  done
  echo "FAILED: ${failed[*]}" >&2
  exit 1
fi

if [ "$(tree)" != "${before}" ]; then
  echo "FAILED: the files changed while the checks ran; run the checks again" >&2
  exit 1
fi
echo "${before}" >"${stamp}"
echo "All checks passed"
