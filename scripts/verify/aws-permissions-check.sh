#!/usr/bin/env bash
# Check offline that the policies of the agent roles allow each AWS call that the layers 10
# to 50 need: platform/stacks/aws/permissions.yaml. OpenTofu renders the policies of
# 00-bootstrap with the real AWS provider and no AWS call
# (platform/stacks/aws/00-bootstrap/tests/permissions.tftest.hcl), and `permaudit check`
# evaluates each entry of the table against them. CI runs it in the job of the AWS stacks.
#
# Usage: scripts/verify/aws-permissions-check.sh
#
# It needs OpenTofu and Go, and runs `tofu init -backend=false` in 00-bootstrap.
set -euo pipefail

root="$(cd "$(dirname "$0")/../.." && pwd)"
stack="${root}/platform/stacks/aws/00-bootstrap"
work="$(mktemp -d)"
trap 'rm -rf "${work}"' EXIT

# No AWS variable of the shell may reach the run: the provider of the test has fake keys.
unset AWS_PROFILE AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN \
  AWS_CREDENTIAL_EXPIRATION AWS_SESSION_EXPIRATION
export AWS_EC2_METADATA_DISABLED=true

tofu -chdir="${stack}" init -backend=false -input=false >"${work}/init.log" ||
  {
    cat "${work}/init.log" >&2
    exit 1
  }
if ! tofu -chdir="${stack}" test -json -verbose -filter=tests/permissions.tftest.hcl \
  >"${work}/policies.json"; then
  echo "tofu test of tests/permissions.tftest.hcl failed:" >&2
  grep -v '"type":"test_plan"' "${work}/policies.json" >&2 || true
  exit 1
fi
cd "${root}"
# Two made-up tags stand for the tags that an organization requires. Each layer puts them on
# what it creates, so they join each create and tag call of the table: the policies must
# allow tag keys other than clanker_*.
go run ./scripts/verify/permaudit check -plan "${work}/policies.json" \
  -required-tag team=check-team-value -required-tag cost-center=check-cost-value
