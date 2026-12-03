#!/usr/bin/env bash
# Check offline that a plan of platform/stacks/aws/40-platform that adds or removes a pack
# reads the address of the load balancer of Envoy at plan time, so that the record of the
# packs and the output public_address show no change (#360). The test
# (aws-pack-plan/pack_plan.tftest.hcl) applies the layer once with mock providers. That
# apply runs the wait script of platform/modules/aws/service-address, so this script puts the
# kubectl stand-in of aws-pack-plan/stand-in on PATH. CI runs it in the job of the AWS stacks.
#
# Usage: scripts/verify/aws-pack-plan-check.sh
#
# It needs OpenTofu, and runs `tofu init -backend=false` in 40-platform.
set -euo pipefail

root="$(cd "$(dirname "$0")/../.." && pwd)"
stack="${root}/platform/stacks/aws/40-platform"

# No AWS variable of the shell may reach the run: every provider of the test is a mock.
unset AWS_PROFILE AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN \
  AWS_CREDENTIAL_EXPIRATION AWS_SESSION_EXPIRATION
export AWS_EC2_METADATA_DISABLED=true
export PATH="${root}/scripts/verify/aws-pack-plan/stand-in:${PATH}"

tofu -chdir="${stack}" init -backend=false -input=false >/dev/null
# The test directory is relative to the layer.
tofu -chdir="${stack}" test -test-directory=../../../../scripts/verify/aws-pack-plan
