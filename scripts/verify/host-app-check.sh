#!/usr/bin/env bash
# Run the steps install and licence of a host pack (docs/PACKS.md E.6 and E.12) in an Ubuntu
# 24.04 container with systemd, as Run Command runs them on the host:
#
#   1. The container makes its stand-ins (host-app/in-container.sh setup): the instance
#      metadata, Systems Manager over HTTPS, a package server, a data volume on a loop
#      device with the name that udev gives an EBS volume, and stub packages. The stub of
#      the application answers like Posit Connect (402 without a valid licence), its licence
#      manager prints the key that it activates, and its package starts a trial unless the
#      install variable of the pack is set.
#   2. OpenTofu plans platform/modules/aws/host-app with the test pack of the 50-app tests,
#      the hook of the pack connect-vm, the stub packages and fake keys. The commands of
#      the deploy document come from that plan.
#   3. The container runs the step install, then the step licence with a licence file, with
#      a licence key, with a key and a file that the application refuses, and checks the
#      files, the first administrator, and that no output and no log holds the key, a line
#      of the file or a password (host-app/in-container.sh scenario).
#
# No call goes to AWS. It needs Docker (a privileged container), OpenTofu, Python 3 and the
# providers of `tofu init` in platform/stacks/aws/50-app. It removes its container, its
# image and its files.
#
# Usage: scripts/verify/host-app-check.sh
set -euo pipefail

root="$(cd "$(dirname "$0")/../.." && pwd)"
here="${root}/scripts/verify/host-app"
image=clanker-host-app-check:local
container="clanker-host-app-check-$$"
work="$(mktemp -d)"

unset AWS_PROFILE AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN \
  AWS_CREDENTIAL_EXPIRATION AWS_SESSION_EXPIRATION
export AWS_EC2_METADATA_DISABLED=true

cleanup() {
  docker rm -f "${container}" >/dev/null 2>&1 || true
  docker rmi "${image}" >/dev/null 2>&1 || true
  rm -r -- "${work}"
}
trap cleanup EXIT

docker build --quiet --tag "${image}" "${here}" >/dev/null
docker run --detach --privileged --name "${container}" --tmpfs /run --tmpfs /run/lock \
  "${image}" >/dev/null
until docker exec "${container}" systemctl is-system-running 2>/dev/null |
  grep -qE 'running|degraded'; do
  sleep 1
done
docker cp "${here}/." "${container}:/check"
docker exec "${container}" /check/in-container.sh setup >"${work}/packages"

# The test pack with the hook of connect-vm and a record of the stub packages.
cp -R "${root}/platform/stacks/aws/50-app/tests/fixtures/ledger" "${work}/ledger"
cp "${root}/packs/connect-vm/host/after-start.sh" "${work}/ledger/host/after-start.sh"
python3 - "${work}/packages" "${work}/ledger/releases/4.2.1.json" <<'PY'
import json, sys
facts = dict(line.split() for line in open(sys.argv[1]))
pool = "https://packages.example.com/pool/"
arch = facts["arch"]
record = {
    "packages": [{"name": "ledger", "arch": arch, "url": pool + "ledger_4.2.1_%s.deb" % arch,
                  "sha256": facts["ledger"]}],
    "runtimes": [{"name": "r", "kind": "deb", "version": "4.6.2", "arch": arch,
                  "url": pool + "r-4.6.2_1_%s.deb" % arch, "sha256": facts["r"],
                  "executable": "/opt/R/4.6.2/bin/R"}],
    "schema_change": True,
}
json.dump(record, open(sys.argv[2], "w"))
PY

# A root module that calls host-app as app-ledger.tf of 50-app does. The provider has fake
# keys and asks AWS nothing: a plan of a new document needs no call.
mkdir "${work}/render"
cat >"${work}/render/main.tf" <<EOF
terraform {
  required_providers {
    aws = { source = "hashicorp/aws", version = "6.73.0" }
  }
}

provider "aws" {
  region                      = "us-east-1"
  access_key                  = "AKIAFAKERENDER000000"
  secret_key                  = "fake"
  skip_credentials_validation = true
  skip_requesting_account_id  = true
  skip_metadata_api_check     = true
  skip_region_validation      = true
}

module "app_ledger" {
  source = "${root}/platform/modules/aws/host-app"

  env_name        = "test-env"
  region          = "us-east-1"
  name            = "ledger"
  release         = "4.2.1"
  pack_dir        = "${work}/ledger"
  database        = { host = "db.example.internal", port = 5432, sslmode = "require" }
  clanker_command = "/usr/local/bin/clanker"
  deploy = {
    port                       = 3939
    data_path                  = "/var/lib/ledger"
    units                      = ["ledger.service"]
    ping_path                  = "/__ping__"
    primary_path               = "/__api__/v1/server_settings/public"
    files                      = [{ source = "host/ledger.conf", path = "/etc/ledger/ledger.conf", mode = "0600" }]
    after_start                = "host/after-start.sh"
    database_password_variable = "LEDGER_DATABASE_PASSWORD"
    install_environment        = { RSTUDIO_INSTALL_NO_LICENSE_INITIALIZATION = "1" }
    inputs = [
      { key = "license-key", kind = "text" },
      { key = "license-file", kind = "file" },
      { key = "admin-password", kind = "generated" },
    ]
    timeout_seconds = 1800
  }
}
EOF
tofu -chdir="${work}/render" init -backend=false -input=false \
  -plugin-dir="${root}/platform/stacks/aws/50-app/.terraform/providers" >/dev/null
tofu -chdir="${work}/render" plan -input=false -refresh=false -out=plan >/dev/null
tofu -chdir="${work}/render" show -json plan | python3 -c '
import json, sys
plan = json.load(sys.stdin)
change = next(c for c in plan["resource_changes"]
              if c["address"] == "module.app_ledger.aws_ssm_document.deploy")
document = json.loads(change["change"]["after"]["content"])
print("\n".join(document["mainSteps"][0]["inputs"]["runCommand"]))
' >"${work}/commands"
docker cp "${work}/commands" "${container}:/check/commands"

# The outputs of the steps stay after a failure, or with OUTPUTS=<directory>.
status=0
docker exec "${container}" /check/in-container.sh scenario || status=$?
outputs="${OUTPUTS:-}"
if [[ ${status} -ne 0 && -z ${outputs} ]]; then
  outputs="$(mktemp -d)"
fi
if [[ -n ${outputs} ]]; then
  mkdir -p "${outputs}"
  docker exec "${container}" sh -c 'cd / && tar -cf - check/out-* var/log/clanker-*.log' |
    tar -xf - -C "${outputs}"
  echo "The outputs of the steps and the log of the steps are in ${outputs}"
fi
if [[ ${status} -ne 0 ]]; then
  exit "${status}"
fi
