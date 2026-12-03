#!/usr/bin/env bash
# Check offline which steps of a host pack the applies of 50-app on AWS run, in the order
# that the live installation of connect-vm meets them (docs/PACKS.md E.12): the first
# install, the update of the platform code, a licence that a person gives later, the same
# licence again, and a new licence. The test (host-app-steps/steps.tftest.hcl) applies
# platform/modules/aws/host-app with mock providers, so its provisioners run the stand-in
# of `clanker host run`, which writes each step into a log. The steps must be install,
# install, licence, licence: the update runs the step install again on the same machine and
# no step licence, and a licence runs only the step licence.
#
# Usage: scripts/verify/host-app-steps-check.sh
#
# It needs OpenTofu, and runs `tofu init -backend=false` in 50-app.
set -euo pipefail

root="$(cd "$(dirname "$0")/../.." && pwd)"
stack="${root}/platform/stacks/aws/50-app"
log="$(mktemp)"
trap 'rm -f "${log}"' EXIT

# No AWS variable of the shell may reach the run: every provider of the test is a mock.
unset AWS_PROFILE AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN \
  AWS_CREDENTIAL_EXPIRATION AWS_SESSION_EXPIRATION
export AWS_EC2_METADATA_DISABLED=true
export CLANKER_STEP_LOG="${log}"

tofu -chdir="${stack}" init -backend=false -input=false \
  -test-directory=../../../../scripts/verify/host-app-steps >/dev/null
# The test directory is relative to the layer.
tofu -chdir="${stack}" test -test-directory=../../../../scripts/verify/host-app-steps \
  -var "clanker_command=${root}/scripts/verify/host-app-steps/stand-in/clanker"

steps="$(paste -s -d ' ' "${log}")"
if [[ ${steps} != "install install licence licence" ]]; then
  echo "FAIL: the steps that ran are \"${steps}\", not \"install install licence licence\"" >&2
  exit 1
fi
echo "RESULT: the steps ran in the order install, install, licence, licence"
