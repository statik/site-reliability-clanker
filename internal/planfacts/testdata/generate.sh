#!/usr/bin/env bash
# Writes the plan fixtures of the tests of package planfacts: the output of
# `tofu show -json` for plans of terraform_data resources. Each plan starts from the state
# that an apply of a first configuration wrote. OpenTofu and jq must be installed. The
# script needs no provider download and no cloud account.
#
# Usage: internal/planfacts/testdata/generate.sh
set -euo pipefail

out="$(cd "$(dirname "$0")" && pwd)/plans"
work="$(mktemp -d)"
trap 'trash "${work}"' EXIT

# plan applies the configuration in $2, plans the configuration in $3 against that state,
# and writes the plan JSON to plans/$1.json.
plan() {
  local dir="${work}/$1"
  mkdir -p "${dir}"
  printf '%s\n' "$2" >"${dir}/main.tf"
  tofu -chdir="${dir}" init -input=false >/dev/null
  tofu -chdir="${dir}" apply -input=false -auto-approve >/dev/null
  printf '%s\n' "$3" >"${dir}/main.tf"
  tofu -chdir="${dir}" plan -input=false -out=plan.bin >/dev/null
  tofu -chdir="${dir}" show -json plan.bin | jq . >"${out}/$1.json"
}

mkdir -p "${out}"

# Every kind of action: create, update, both orders of a replacement, delete, no-op and a
# read of a data source that waits for a value known only after the apply. The ${...} in the
# configuration is for OpenTofu, so the shell must not expand it.
# shellcheck disable=SC2016
plan every-action '
resource "terraform_data" "kept" {
  input = "same"
}
resource "terraform_data" "changed" {
  input = "before"
}
resource "terraform_data" "replaced" {
  triggers_replace = "before"
}
resource "terraform_data" "replaced_first" {
  triggers_replace = "before"
  lifecycle {
    create_before_destroy = true
  }
}
resource "terraform_data" "destroyed" {
  input = "gone"
}
output "kept" {
  value = "same"
}
output "changed" {
  value = "before"
}
output "removed" {
  value = "gone"
}' '
resource "terraform_data" "kept" {
  input = "same"
}
resource "terraform_data" "changed" {
  input = "after"
}
resource "terraform_data" "replaced" {
  triggers_replace = "after"
}
resource "terraform_data" "replaced_first" {
  triggers_replace = "after"
  lifecycle {
    create_before_destroy = true
  }
}
resource "terraform_data" "created" {
  input = "new"
}
data "terraform_remote_state" "read" {
  backend = "local"
  config = {
    path = "${terraform_data.created.id}.tfstate"
  }
}
output "kept" {
  value = "same"
}
output "changed" {
  value = "after"
}
output "added" {
  value = "new"
}'

# A plan that only destroys: the case of issue 172.
plan destroy-only '
resource "terraform_data" "kept" {
  input = "same"
}
resource "terraform_data" "destroyed" {
  input = "gone"
}' '
resource "terraform_data" "kept" {
  input = "same"
}'

# A plan that removes a resource from the state and keeps the object: the action forget.
plan forget '
resource "terraform_data" "forgotten" {
  input = "kept outside"
}' '
removed {
  from = terraform_data.forgotten
  lifecycle {
    destroy = false
  }
}'
