#!/usr/bin/env bash
# Check offline that the role bindings of the Google Cloud agent identities grant each
# permission that the layers 10 to 50 need, and no sensitive permission more:
# platform/stacks/gcp/permissions.yaml. OpenTofu plans the module agent-identities with a mock
# google provider and no Google call (platform/stacks/gcp/00-bootstrap/tests/
# permissions.tftest.hcl), and `permaudit gcp-check` evaluates each entry of the table against
# the planned bindings and platform/stacks/gcp/role-permissions.yaml. CI runs it in the job of
# the Google Cloud stacks.
#
# Usage: scripts/verify/gcp-permissions-check.sh
#        scripts/verify/gcp-permissions-check.sh --render FILE --project ID --env NAME
#
# With --render, it only plans the bindings for the project ID and the environment NAME and
# writes the tofu test output to FILE, which must be outside the checkout:
# `clanker gcp audit setup --render FILE` makes the accounts and bindings of that plan.
#
# It needs OpenTofu and Go, and runs `tofu init -backend=false` in 00-bootstrap.
set -euo pipefail

root="$(cd "$(dirname "$0")/../.." && pwd)"
stack="${root}/platform/stacks/gcp/00-bootstrap"
render=""
project=""
env=""
while [ "$#" -gt 0 ]; do
  case "$1" in
  --render)
    render="$2"
    shift 2
    ;;
  --project)
    project="$2"
    shift 2
    ;;
  --env)
    env="$2"
    shift 2
    ;;
  *)
    echo "usage: $0 [--render FILE --project ID --env NAME]" >&2
    exit 2
    ;;
  esac
done
if [ -n "${render}" ] && { [ -z "${project}" ] || [ -z "${env}" ]; }; then
  echo "--render needs --project and --env" >&2
  exit 2
fi

work="$(mktemp -d)"
trap 'rm -rf "${work}"' EXIT

# No Google credential of the shell may reach the run: the provider is a mock.
unset GOOGLE_APPLICATION_CREDENTIALS GOOGLE_OAUTH_ACCESS_TOKEN GOOGLE_CREDENTIALS \
  CLOUDSDK_CONFIG GOOGLE_PROJECT GOOGLE_CLOUD_PROJECT

tofu -chdir="${stack}" init -backend=false -input=false >"${work}/init.log" ||
  {
    cat "${work}/init.log" >&2
    exit 1
  }
vars=()
if [ -n "${render}" ]; then
  vars=(-var "project_id=${project}" -var "env_name=${env}"
    -var "postgres_admin_secret=clanker-${env}-postgres-admin")
fi
if ! tofu -chdir="${stack}" test -json -verbose -filter=tests/permissions.tftest.hcl \
  "${vars[@]+"${vars[@]}"}" >"${work}/bindings.json"; then
  echo "tofu test of tests/permissions.tftest.hcl failed:" >&2
  grep -v '"type":"test_plan"' "${work}/bindings.json" >&2 || true
  exit 1
fi
cd "${root}"
if [ -n "${render}" ]; then
  case "$(cd "$(dirname "${render}")" && pwd)/" in
  "${root}"/*)
    echo "${render} is inside the checkout; write it outside, it names the project" >&2
    exit 2
    ;;
  esac
  cp "${work}/bindings.json" "${render}"
  echo "Wrote the planned bindings of ${env} in ${project} to ${render}"
  exit 0
fi
go run ./scripts/verify/permaudit gcp-check -plan "${work}/bindings.json"
