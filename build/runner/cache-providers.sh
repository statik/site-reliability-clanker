#!/usr/bin/env bash
# Fill the provider cache of the runner image. It runs `tofu init -backend=false` in a copy
# of each AWS and Google Cloud stack with TF_PLUGIN_CACHE_DIR set to the cache, so that a job
# finds each provider there and downloads none.
#
# OpenTofu takes a provider from the cache only when the lock file holds the hash of the
# provider for this platform. When the hash is missing, init writes it into the lock file.
# So a lock file that init changed fails the build.
#
# The image is built for linux/arm64 (Fargate) and linux/amd64 (Cloud Run), and the build
# runs this script once on each platform. So a lock file without the hash of either platform
# fails the build.
#
# Usage: cache-providers.sh PLATFORM_DIR CACHE_DIR
set -euo pipefail

source_dir="$1"
export TF_PLUGIN_CACHE_DIR="$2"
mkdir -p "${TF_PLUGIN_CACHE_DIR}"
platform="$(tofu version | sed -n 's/^on //p')"
work="$(mktemp -d)"
cp -R "${source_dir}" "${work}/platform"

# A registry that does not answer in time fails one init, so init gets three attempts, 10 and
# 20 seconds apart. It prints the output of the last attempt.
init_attempts=3
init_with_retries() {
  local attempt output
  for attempt in $(seq 1 "${init_attempts}"); do
    if output="$(tofu -chdir="$1" init -backend=false -input=false -no-color 2>&1)"; then
      return 0
    fi
    if [ "${attempt}" -lt "${init_attempts}" ]; then
      echo "tofu init attempt ${attempt} failed in ${1#"${work}/"}; trying again" >&2
      sleep $((attempt * 10))
    fi
  done
  echo "${output}"
  return 1
}

failed=0
for stack in "${work}"/platform/stacks/aws/*/ "${work}"/platform/stacks/gcp/*/; do
  name="${stack#"${work}/"}"
  lock="${stack}.terraform.lock.hcl"
  if [ ! -f "${lock}" ]; then
    echo "${name} has no .terraform.lock.hcl" >&2
    failed=1
    continue
  fi
  cp "${lock}" "${work}/lock.before"
  if ! output="$(init_with_retries "${stack}")"; then
    echo "${output}" >&2
    echo "tofu init failed in ${name} after ${init_attempts} attempts" >&2
    failed=1
    continue
  fi
  if ! cmp -s "${work}/lock.before" "${lock}"; then
    echo "The lock file of ${name} has no hash for ${platform}. Run tofu providers lock" \
      "with -platform=${platform} and each platform that the lock file has now." >&2
    failed=1
  fi
done
rm -rf "${work}"
exit "${failed}"
