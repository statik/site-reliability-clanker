#!/usr/bin/env bash
# Run the product path of S.R.C. on AWS against AWS Emulator (github.com/aws/aws-emulator), a
# local program that serves the AWS APIs with the state in memory. No call goes to AWS.
#
# What runs against the emulator, with the files and the commands of the product:
# - the home stack (internal/setup/stack/aws), phase 1 and phase 2, with OpenTofu, in the
#   directory that `clanker install --cloud aws` uses;
# - `clanker bootstrap --cloud aws`: layer 00-bootstrap, its state moved into the bucket,
#   the setting CLANKER_AWS_BOOTSTRAP in Parameter Store;
# - the policies of IAM and KMS: the emulator evaluates them, so the check reads the
#   settings of the core with the session of the role of the core, and checks that the
#   planner cannot read them;
# - the scope of the agent roles (aws-emulator-scope.sh): the appliers, the runbook role and
#   the planner cannot change, delete or read the data of an instance, a security group, a
#   bucket, a database, a role, a secret, log events or a parameter of another team or of
#   another environment;
# - the core as a process on this machine (not Nanos: the emulator boots no image), in AWS
#   mode, with the session of the role of the core. It reads its settings from Parameter
#   Store and gets STS sessions of the agent roles of 00-bootstrap. The blank-slate work item
#   plans and applies the real stacks of platform/stacks/aws in runner tasks, with the state
#   in the bucket of the emulator;
# - `clanker uninstall --cloud aws`: first with the tag of the environment removed from a
#   security group of the home stack, which the guard of the plan must refuse, and then
#   twice with the tag back, each run ending with the proof that nothing is left; then a
#   list of what the emulator holds.
#
# What does not: see "aws-emulator-check.sh" in scripts/verify/README.md. In short, the
# emulator runs no real container or Kubernetes data plane and no language model, so fakeaws
# runs the runner tasks with Docker and answers Bedrock, a PostgreSQL container is the
# database of the core, and fakeidp is the identity provider. The blank-slate work item
# applies 10-network and 20-cluster; the apply of 30-data fails on gaps of the emulator, and
# the check expects that failure. It applies four workarounds for gaps of the emulator and
# prints each.
#
# Usage: scripts/verify/aws-emulator-check.sh
#
# It needs Docker Desktop, Go, OpenTofu, the AWS CLI v2, jq and curl. It downloads the
# package of the emulator (about 210 MB), checks its SHA-256 and builds an image of about
# 2 GB, unless EMULATOR_IMAGE names one. It builds the runner image from the commit, unless
# RUNNER_IMAGE names one. It removes the images that it built, its containers and its
# processes at the end. It does not touch the local demo or kind. It takes about 30 minutes.
set -euo pipefail

repo="$(cd "$(dirname "$0")/../.." && pwd)"
work="$(mktemp -d)"
real_home="${HOME}"
emulator_version="1.0.918"
emulator_rpm="aws-emulator-${emulator_version}-1-aarch64.rpm"
emulator_sha256="d4c0dc26d4043d858d94b7b12bea8e47b5a5903556ce43bc3af98915500baa9c"
emulator_url="https://downloads.aws.com/aws-emulator/packages/aws-emulator/LTS/${emulator_rpm}"
emulator="clanker-emulator-check-$$"
database="clanker-emulator-check-db-$$"
# Free ports, so that two runs on one machine do not meet. The script fails when it finds none.
# The emulator takes its own port and the 20 after it, so each of the four spans has 21 ports.
# EMULATOR_PORT sets the first port of the emulator.
ports="$(python3 -I "${repo}/scripts/verify/free_ports.py" 4 --span 21)"
{
  read -r port
  read -r idp_port
  read -r aws_port
  read -r free_emulator_port
} <<<"${ports}"
emulator_port="${EMULATOR_PORT:-${free_emulator_port}}"
base="http://localhost:${port}"
idp="http://127.0.0.1:${idp_port}"
env_name="emu"
region="us-east-1"
account="000000000000"
image="${RUNNER_IMAGE:-}"
own_image=""
emulator_image="${EMULATOR_IMAGE:-}"
own_emulator_image=""
# The value of the required tag is made up. The check looks for it in the log of the core.
team_tag="check-team-value-$$"
core=""
provider=""
standin=""
failures=0

cleanup() {
  for pid in "${core}" "${provider}" "${standin}"; do
    if [ -n "${pid}" ]; then kill "${pid}" 2>/dev/null || true; fi
  done
  if [ -n "${standin}" ]; then wait "${standin}" 2>/dev/null || true; fi
  docker rm -f "${database}" "${emulator}" >/dev/null 2>&1 || true
  if [ -n "${own_image}" ]; then docker image rm "${own_image}" >/dev/null 2>&1 || true; fi
  if [ -n "${own_emulator_image}" ]; then
    docker image rm "${own_emulator_image}" >/dev/null 2>&1 || true
  fi
}
trap cleanup EXIT

fail() {
  echo "FAILED: $1"
  failures=$((failures + 1))
}

# workaround prints a change that the check makes only because of a gap of the emulator.
workaround() {
  echo "WORKAROUND for the emulator: $1"
}

sql() {
  docker exec "${database}" psql -U postgres -d clanker -At -c "$1"
}

q() {
  aws "$@" --output text
}

for name in $(env | sed -n 's/^\(AWS_[A-Z0-9_]*\)=.*/\1/p'); do
  unset "${name}"
done

echo "== build the core, the stand-ins and the runner image"
cd "${repo}"
if [ -z "${image}" ] && [ -n "$(git status --porcelain)" ]; then
  echo "the checkout has changes that are not committed; the runner image holds only committed files"
  exit 1
fi
mkdir -p "${work}/bin" "${work}/tmp" "${work}/tasks" "${work}/cwd" "${work}/source"
go build -o "${work}/bin/clanker" ./cmd/clanker
go build -o "${work}/bin/fakeidp" ./scripts/verify/fakeidp
go build -o "${work}/bin/fakeaws" ./scripts/verify/fakeaws
if [ -z "${image}" ]; then
  image="clanker-runner:emulator-check-$$"
  own_image="${image}"
  make runner-image RUNNER_IMAGE="${image}" >"${work}/image.log" 2>&1 ||
    {
      tail -20 "${work}/image.log"
      exit 1
    }
fi

echo "== the image of AWS Emulator ${emulator_version}, with telemetry off"
if [ -z "${emulator_image}" ]; then
  mkdir -p "${work}/emulator-image"
  curl -fsSL -o "${work}/emulator-image/aws-emulator.rpm" "${emulator_url}"
  echo "${emulator_sha256}  ${work}/emulator-image/aws-emulator.rpm" | shasum -a 256 -c - >/dev/null
  cp scripts/verify/awsemulator/Dockerfile "${work}/emulator-image/"
  emulator_image="clanker-emulator-check:$$"
  own_emulator_image="${emulator_image}"
  docker build -q -t "${emulator_image}" "${work}/emulator-image" >/dev/null
  rm "${work}/emulator-image/aws-emulator.rpm"
fi
docker run --rm "${emulator_image}" -v | sed -n 1p

echo "== start the emulator on 127.0.0.1:${emulator_port}"
ehome="${work}/emulator-home"
mkdir -p "${ehome}/.aws/emulator"
range="$((emulator_port + 1))-$((emulator_port + 20))"
docker run -d --name "${emulator}" --memory=4g --memory-swap=4g \
  -p "127.0.0.1:${emulator_port}:${emulator_port}" -p "127.0.0.1:${range}:${range}" \
  -e EMULATOR_LISTENER_PORT_RANGE="${range}" -e EMULATOR_TELEMETRY=off -e HOME="${ehome}" \
  -v "${ehome}/.aws/emulator:${ehome}/.aws/emulator" \
  "${emulator_image}" -p "${emulator_port}" --telemetry off --idle-timeout 7200 >/dev/null
files="${ehome}/.aws/emulator/${emulator_port}"
for attempt in $(seq 1 60); do
  if curl -fs --cacert "${files}/ca.pem" "https://127.0.0.1:${emulator_port}/__admin/health" \
    >/dev/null 2>&1; then break; fi
  if [ "${attempt}" = 60 ]; then
    echo "FAILED: the emulator did not start"
    docker logs "${emulator}" 2>&1 | tail -20
    exit 1
  fi
  sleep 1
done
docker logs "${emulator}" 2>&1 | grep -q 'telemetry: disabled' ||
  fail "the emulator does not say that its telemetry is off"
mkdir -p "${work}/aws"
printf '[profile emulator]\nregion = %s\n' "${region}" >"${work}/aws/config"
sed 's/^\[default\]/[emulator]/' "${files}/emulator_credentials" >"${work}/aws/credentials"
chmod 600 "${work}/aws/credentials"
export AWS_CONFIG_FILE="${work}/aws/config" AWS_SHARED_CREDENTIALS_FILE="${work}/aws/credentials"
export AWS_PROFILE=emulator AWS_REGION="${region}" AWS_CA_BUNDLE="${files}/ca.pem"
export AWS_ENDPOINT_URL="https://127.0.0.1:${emulator_port}"
export AWS_ENDPOINT_URL_S3="${AWS_ENDPOINT_URL}" AWS_EC2_METADATA_DISABLED=true
export AWS_DISABLE_HOST_PREFIX_INJECTION=true AWS_PAGER=""
caller="$(q sts get-caller-identity --query Account)"
if [ "${caller}" != "${account}" ]; then
  echo "FAILED: the calls reach the account ${caller}, not the emulator"
  exit 1
fi

# The AWS SDK puts the account into the host of S3 Control (000000000000.127.0.0.1), which
# cannot reach the emulator. OpenTofu sends those calls through HTTP_PROXY to fakeaws, which
# answers MethodNotAllowed, and the AWS provider then tags each bucket with the S3 calls.
with_s3_control() {
  HTTP_PROXY="http://127.0.0.1:${aws_port}" \
    AWS_ENDPOINT_URL_S3_CONTROL="http://127.0.0.1:${aws_port}" "$@"
}

echo "== start the stand-ins: fakeaws runs the runner tasks in the network of the emulator"
"${work}/bin/fakeidp" --addr "127.0.0.1:${idp_port}" >"${work}/idp.log" 2>&1 &
provider=$!
"${work}/bin/fakeaws" --addr "127.0.0.1:${aws_port}" --record "${work}/record.jsonl" \
  --tokens "${work}/tokens.txt" --logs "${work}/tasks" --image "${image}" \
  --network "container:${emulator}" \
  --task-volume "${files}/ca.pem:/etc/clanker-emulator/ca.pem:ro" \
  --task-env "AWS_ENDPOINT_URL=https://127.0.0.1:${emulator_port}" \
  --task-env "AWS_ENDPOINT_URL_S3=https://127.0.0.1:${emulator_port}" \
  --task-env AWS_CA_BUNDLE=/etc/clanker-emulator/ca.pem \
  --task-env AWS_EC2_METADATA_DISABLED=true \
  --task-env "AWS_ENDPOINT_URL_S3_CONTROL=http://s3-control.invalid:${aws_port}" \
  --task-env "HTTP_PROXY=http://host.docker.internal:${aws_port}" \
  --task-env NO_PROXY=host.docker.internal,127.0.0.1,localhost \
  >"${work}/fakeaws.log" 2>&1 &
standin=$!
docker run -d --name "${database}" -p 127.0.0.1::5432 -e POSTGRES_PASSWORD=check \
  -e POSTGRES_DB=clanker postgres:18.7 >/dev/null
db_address="$(docker port "${database}" 5432/tcp | head -n 1)"
for _ in $(seq 1 60); do
  if docker exec "${database}" pg_isready -U postgres -d clanker >/dev/null 2>&1 &&
    curl -fs -o /dev/null "${idp}/.well-known/openid-configuration"; then break; fi
  sleep 1
done

echo "== the account before the installation: a VPC, two private subnets with a NAT gateway," \
  "and no router"
vpc="$(q ec2 create-vpc --cidr-block 10.80.0.0/16 --query Vpc.VpcId)"
subnet_a="$(q ec2 create-subnet --vpc-id "${vpc}" --cidr-block 10.80.1.0/24 \
  --availability-zone "${region}a" --query Subnet.SubnetId)"
subnet_b="$(q ec2 create-subnet --vpc-id "${vpc}" --cidr-block 10.80.2.0/24 \
  --availability-zone "${region}b" --query Subnet.SubnetId)"
public="$(q ec2 create-subnet --vpc-id "${vpc}" --cidr-block 10.80.100.0/24 \
  --availability-zone "${region}a" --query Subnet.SubnetId)"
gateway="$(q ec2 create-internet-gateway --query InternetGateway.InternetGatewayId)"
aws ec2 attach-internet-gateway --internet-gateway-id "${gateway}" --vpc-id "${vpc}"
public_routes="$(q ec2 create-route-table --vpc-id "${vpc}" --query RouteTable.RouteTableId)"
aws ec2 create-route --route-table-id "${public_routes}" --destination-cidr-block 0.0.0.0/0 \
  --gateway-id "${gateway}" >/dev/null
aws ec2 associate-route-table --route-table-id "${public_routes}" --subnet-id "${public}" >/dev/null
address="$(q ec2 allocate-address --domain vpc --query AllocationId)"
nat="$(q ec2 create-nat-gateway --subnet-id "${public}" --allocation-id "${address}" \
  --query NatGateway.NatGatewayId)"
aws ec2 wait nat-gateway-available --nat-gateway-ids "${nat}"
routes="$(q ec2 create-route-table --vpc-id "${vpc}" --query RouteTable.RouteTableId)"
aws ec2 create-route --route-table-id "${routes}" --destination-cidr-block 0.0.0.0/0 \
  --nat-gateway-id "${nat}" >/dev/null
for subnet in "${subnet_a}" "${subnet_b}"; do
  aws ec2 associate-route-table --route-table-id "${routes}" --subnet-id "${subnet}" >/dev/null
done
zone="$(q route53 create-hosted-zone --name emulator-check.example.com \
  --caller-reference "check-$$" --query HostedZone.Id)"
zone="${zone#/hostedzone/}"

echo "== home stack phase 1, in the directory of the installer"
# The installer keeps each environment in ~/.clanker/aws/<env>. The check gives it a home
# of its own. Docker keeps its settings, and tenv, which can provide tofu, finds its
# versions through TENV_ROOT.
export DOCKER_CONFIG="${DOCKER_CONFIG:-${real_home}/.docker}"
export HOME="${work}/home"
if [ -d "${real_home}/.tenv" ]; then export TENV_ROOT="${TENV_ROOT:-${real_home}/.tenv}"; fi
if [ -d "${real_home}/.terraform.d/plugin-cache" ]; then
  export TF_PLUGIN_CACHE_DIR="${TF_PLUGIN_CACHE_DIR:-${real_home}/.terraform.d/plugin-cache}"
fi
dir="${HOME}/.clanker/aws/${env_name}"
mkdir -p "${dir}"
chmod 700 "${dir}"
cat >"${dir}/home.tfvars" <<EOF
env_name = "${env_name}"
region = "${region}"
vpc_id = "${vpc}"
private_subnet_ids = ["${subnet_a}", "${subnet_b}"]
access_cidrs = ["192.168.40.0/24"]
zone_id = "${zone}"
required_tags = {
  "example:team" = "${team_tag}"
}
application_name = "paperboat"
bedrock_models = {
  author = "us.amazon.nova-pro-v1:0"
  explainer = "us.amazon.nova-lite-v1:0"
  investigator = "us.amazon.nova-pro-v1:0"
  reviewer = "us.amazon.nova-pro-v1:0"
  triage = "us.amazon.nova-micro-v1:0"
}
EOF
chmod 600 "${dir}/home.tfvars"
cp -R internal/setup/stack/aws "${dir}/stack"
home_tofu() {
  (cd "${dir}/stack" && TF_DATA_DIR="${dir}/tfdata" TF_IN_AUTOMATION=1 TF_INPUT=0 \
    TF_VAR_keycloak_realm="$(cat "${repo}/internal/setup/stack/keycloak-realm.json")" \
    with_s3_control tofu "$@")
}
home_tofu init -no-color -input=false -backend-config=path="${dir}/home.tfstate" \
  >"${work}/home-init.log"
if ! home_tofu apply -no-color -input=false -auto-approve -var-file="${dir}/home.tfvars" \
  >"${work}/home-1.log" 2>&1; then
  tail -30 "${work}/home-1.log"
  echo "FAILED: phase 1 of the home stack; see ${work}/home-1.log"
  exit 1
fi
outputs="$(home_tofu output -json)"
output() { jq -r --arg name "$1" '.[$name].value' <<<"${outputs}"; }
core_role="$(output core_role_arn)"
key="$(output parameter_key_arn)"
path="$(output parameter_path)"
echo "phase 1: $(grep -c 'Creation complete' "${work}/home-1.log") resources, the role ${core_role}"
count="$(q acm list-certificates --query 'length(CertificateSummaryList)')"
pending="$(q acm list-certificates --query "length(CertificateSummaryList[?Status!='ISSUED'])")"
if [ "${count}" = 0 ] || [ "${pending}" != 0 ]; then
  fail "a certificate is not issued after its DNS validation"
fi
# Without a router, the load balancer admits the range of the VPC and the access range.
balancer_group="$(q ec2 describe-security-groups --filters \
  "Name=group-name,Values=clanker-${env_name}-load-balancer" --query 'SecurityGroups[0].GroupId')"
admitted="$(aws ec2 describe-security-group-rules --filters "Name=group-id,Values=${balancer_group}" \
  --query 'SecurityGroupRules[?!IsEgress].[CidrIpv4, FromPort, ReferencedGroupInfo.GroupId]' \
  --output text | sort | tr '\t\n' ' ;')"
[ "${admitted}" = "10.80.0.0/16 443 None;10.80.0.0/16 80 None;192.168.40.0/24 443 None;192.168.40.0/24 80 None;" ] ||
  fail "the load balancer admits ${admitted}, want 443 and 80 from 10.80.0.0/16 and 192.168.40.0/24"

echo "== clanker bootstrap --cloud aws"
if ! with_s3_control "${work}/bin/clanker" bootstrap --cloud aws --env "${env_name}" \
  --profile emulator --region "${region}" --data "${dir}/layers" --source "${repo}" \
  --pack "${repo}/apps/paperboat" --broker-principal "${core_role}" --parameter-path "${path}" \
  --kms-key "${key}" >"${work}/bootstrap.log" 2>&1; then
  tail -30 "${work}/bootstrap.log"
  echo "FAILED: the bootstrap; see ${work}/bootstrap.log"
  exit 1
fi
bucket="clanker-${env_name}-state-${account}"
grep -q "Moving the state of 00-bootstrap into the bucket ${bucket}" "${work}/bootstrap.log" ||
  fail "the bootstrap did not move the state of 00-bootstrap into the bucket"
[ "$(q s3api list-objects-v2 --bucket "${bucket}" --query 'Contents[].Key')" = \
  "${env_name}/00-bootstrap.tfstate" ] || fail "the bucket does not hold the state of 00-bootstrap"
q ssm get-parameter --name "${path}/CLANKER_AWS_BOOTSTRAP" --query Parameter.Type |
  grep -qx SecureString || fail "the bootstrap did not write CLANKER_AWS_BOOTSTRAP"

echo "== home stack phase 2, with a stand-in for the image of the core"
# ops cannot build an image in the emulator. The check registers one as ops does, from a
# snapshot, and tags both as the installer does. The runner image has a layer of more than
# 128 MiB, which the registry of the emulator refuses, so the runner digest is the one of
# the local image and fakeaws runs that image.
volume="$(q ec2 create-volume --availability-zone "${region}a" --size 1 --query VolumeId)"
aws ec2 wait volume-available --volume-ids "${volume}"
snapshot="$(q ec2 create-snapshot --volume-id "${volume}" --query SnapshotId)"
aws ec2 wait snapshot-completed --snapshot-ids "${snapshot}"
aws ec2 delete-volume --volume-id "${volume}"
ami="$(q ec2 register-image --name "clanker-${env_name}-core-check" --architecture arm64 \
  --root-device-name /dev/sda1 --virtualization-type hvm --ena-support --boot-mode uefi \
  --block-device-mappings "DeviceName=/dev/sda1,Ebs={SnapshotId=${snapshot},VolumeType=gp3}" \
  --query ImageId)"
aws ec2 create-tags --resources "${ami}" "${snapshot}" --tags "Key=clanker_env,Value=${env_name}"
digest="$(docker image inspect --format '{{.Id}}' "${image}")"
if ! home_tofu apply -no-color -input=false -auto-approve -var-file="${dir}/home.tfvars" \
  -var="runner_image_digest=${digest}" -var="core_image_id=${ami}" >"${work}/home-2.log" 2>&1; then
  tail -30 "${work}/home-2.log"
  echo "FAILED: phase 2 of the home stack; see ${work}/home-2.log"
  exit 1
fi
jq -n --arg env "${env_name}" --arg digest "${digest}" --arg ami "${ami}" \
  '{env: $env, applied: {runner_digest: $digest, core_image: $ami}, installed: true}' \
  >"${dir}/install.json"
runner_setting="$(q ssm get-parameter --name "${path}/CLANKER_AWS_RUNNER" --with-decryption \
  --query Parameter.Value)"
[ "$(jq -r .task_definition <<<"${runner_setting}")" = \
  "arn:aws:ecs:${region}:${account}:task-definition/clanker-${env_name}-runner:1" ] ||
  fail "phase 2 did not write the task definition into CLANKER_AWS_RUNNER: ${runner_setting}"

echo "== the session of the role of the core, as the metadata service of its instance gives it"
role="${core_role##*/}"
aws iam get-role --role-name "${role}" --query Role.AssumeRolePolicyDocument --output json |
  jq --arg user "arn:aws:iam::${account}:user/emulator" '.Statement += [{Sid: "EmulatorCheck",
    Effect: "Allow", Principal: {AWS: $user}, Action: "sts:AssumeRole"}]' >"${work}/trust.json"
aws iam update-assume-role-policy --role-name "${role}" --policy-document "file://${work}/trust.json"
workaround "the role ${role} also trusts the user of the emulator: no instance metadata service"
session="$(aws sts assume-role --role-arn "${core_role}" --role-session-name i-0emulatorcheck \
  --duration-seconds 3600 --query Credentials --output json)"
# The keys of a session win over the profile only without AWS_PROFILE.
as_core() {
  env -u AWS_PROFILE AWS_ACCESS_KEY_ID="$(jq -r .AccessKeyId <<<"${session}")" \
    AWS_SECRET_ACCESS_KEY="$(jq -r .SecretAccessKey <<<"${session}")" \
    AWS_SESSION_TOKEN="$(jq -r .SessionToken <<<"${session}")" "$@"
}

echo "== IAM: the agent roles of 00-bootstrap, as the emulator evaluates their policies"
as_core aws ssm get-parameters-by-path --path "${path}" --with-decryption \
  --query 'length(Parameters)' --output text >/dev/null ||
  fail "the role of the core cannot read its settings"
planner="$(as_core aws sts assume-role \
  --role-arn "arn:aws:iam::${account}:role/clanker/clanker-${env_name}-planner" \
  --role-session-name check-planner --tags "Key=clanker_env,Value=${env_name}" \
  "Key=clanker_layer,Value=10-network" --query Credentials --output json)"
as_planner() {
  env -u AWS_PROFILE AWS_ACCESS_KEY_ID="$(jq -r .AccessKeyId <<<"${planner}")" \
    AWS_SECRET_ACCESS_KEY="$(jq -r .SecretAccessKey <<<"${planner}")" \
    AWS_SESSION_TOKEN="$(jq -r .SessionToken <<<"${planner}")" "$@"
}
# The ECS of the emulator does not evaluate IAM, so the denial of ecs:DescribeTasks, which
# shows the job tokens of the runner tasks, cannot be checked here.
for call in "ssm get-parameter --name ${path}/CLANKER_SIGNING_KEY --with-decryption" \
  "ssm get-parameters-by-path --path ${path}"; do
  # shellcheck disable=SC2086 # Each call is a list of words.
  if as_planner aws ${call} >/dev/null 2>"${work}/denied.txt" ||
    ! grep -q AccessDenied "${work}/denied.txt"; then
    fail "the planner is not denied: aws ${call}"
  fi
done
if as_core aws sts assume-role \
  --role-arn "arn:aws:iam::${account}:role/clanker/clanker-${env_name}-applier-10-network" \
  --role-session-name check-applier --tags "Key=clanker_env,Value=${env_name}" \
  "Key=clanker_layer,Value=10-network" >/dev/null 2>&1; then
  fail "an applier session without a grant tag was issued"
fi
as_core aws sts assume-role \
  --role-arn "arn:aws:iam::${account}:role/clanker/clanker-${env_name}-applier-10-network" \
  --role-session-name check-applier --tags "Key=clanker_env,Value=${env_name}" \
  "Key=clanker_layer,Value=10-network" "Key=clanker_grant,Value=G-check" >/dev/null ||
  fail "the role of the core cannot get an applier session with a grant"

# The emulator does not give iam:PermissionsBoundary of the role that a call changes to
# AttachRolePolicy, DetachRolePolicy, PutRolePolicy and DeleteRolePolicy, so the boundary of
# 00-bootstrap denies them also on a role that carries the boundary. AWS documents that key
# for these calls. The condition stays for CreateRole and PutRolePermissionsBoundary.
boundary="arn:aws:iam::${account}:policy/clanker-${env_name}-boundary"
version="$(q iam get-policy --policy-arn "${boundary}" --query Policy.DefaultVersionId)"
aws iam get-policy-version --policy-arn "${boundary}" --version-id "${version}" \
  --query PolicyVersion.Document --output json |
  jq '.Statement |= map(if .Sid == "NewRolesMustCarryThisBoundary" then
    .Action = ["iam:CreateRole", "iam:PutRolePermissionsBoundary"] else . end)' \
    >"${work}/boundary.json"
aws iam create-policy-version --policy-arn "${boundary}" --set-as-default \
  --policy-document "file://${work}/boundary.json" >/dev/null
workaround "the boundary keeps its condition only for CreateRole and PutRolePermissionsBoundary"

echo "== the size of each policy of 00-bootstrap, without white space (IAM allows 6144)"
for name in boundary scope scope-tags scope-hosts scope-workload; do
  arn="arn:aws:iam::${account}:policy/clanker-${env_name}-${name}"
  size="$(aws iam get-policy-version --policy-arn "${arn}" --version-id "$(q iam get-policy \
    --policy-arn "${arn}" --query Policy.DefaultVersionId)" --query PolicyVersion.Document \
    --output json | jq -c . | tr -d ' \n\t' | wc -c | tr -d ' ')"
  echo "clanker-${env_name}-${name}: ${size}"
  [ "${size}" -le 6144 ] || fail "the policy clanker-${env_name}-${name} is larger than IAM allows"
done

echo "== the scope of the agent roles: resources of another team and of another environment"
jq -c . <<<"${session}" >"${work}/broker.json"
if scripts/verify/aws-emulator-scope.sh "${env_name}" "${account}" "${vpc}" "${subnet_a}" \
  "${subnet_b}" "${work}/broker.json" >"${work}/scope.log" 2>&1; then
  echo "$(grep -c '^refused:' "${work}/scope.log") calls refused," \
    "$(grep -c '^allowed:' "${work}/scope.log") calls of the environment allowed;" \
    "see ${work}/scope.log"
  tail -1 "${work}/scope.log"
else
  grep -E '^(FAILED|SCOPE)' "${work}/scope.log" || tail -20 "${work}/scope.log"
  fail "the scope of the agent roles; see ${work}/scope.log"
fi
# The emulator counts each condition of a policy for EC2, EKS and RDS as true, so the Deny
# statements of scope-tags, which test the tag clanker_env, would refuse the layers their own
# resources as well. The scope check above ran with them; the layers run without them.
tags_policy="arn:aws:iam::${account}:policy/clanker-${env_name}-scope-tags"
printf '%s' '{"Version": "2012-10-17", "Statement": [{"Sid": "EmulatorCheck", "Effect": "Deny",
  "Action": "ec2:GetPasswordData", "Resource": "*"}]}' >"${work}/scope-tags.json"
aws iam create-policy-version --policy-arn "${tags_policy}" --set-as-default \
  --policy-document "file://${work}/scope-tags.json" >/dev/null
workaround "the layers run without the tag statements of clanker-${env_name}-scope-tags"

echo "== the settings that the emulator cannot serve: database, identity provider, public URL"
put() {
  aws ssm put-parameter --name "${path}/$1" --type SecureString --key-id "${key}" \
    --value "$2" --overwrite >/dev/null
}
put CLANKER_DATABASE_URL "postgres://postgres:check@${db_address}/clanker?sslmode=disable"
put CLANKER_OIDC_ISSUER "${idp}"
put CLANKER_PUBLIC_URL "${base}"
git archive --format=tar HEAD platform runbooks apps/paperboat | tar -x -C "${work}/source"

echo "== the core on this machine, in AWS mode, with the session of the role of the core"
cd "${work}/cwd"
env -i PATH=/usr/bin:/bin HOME="${work}/home-of-the-core" TMPDIR="${work}/tmp" \
  CLANKER_PARAMETER_PATH="${path}" AWS_REGION="${region}" \
  CLANKER_TEST_AWS_ENDPOINT="https://127.0.0.1:${emulator_port}" \
  CLANKER_TEST_AWS_CA_BUNDLE="${files}/ca.pem" \
  CLANKER_TEST_AWS_ENDPOINT_ECS="http://127.0.0.1:${aws_port}" \
  CLANKER_TEST_AWS_ENDPOINT_BEDROCK="http://127.0.0.1:${aws_port}" \
  AWS_ACCESS_KEY_ID="$(jq -r .AccessKeyId <<<"${session}")" \
  AWS_SECRET_ACCESS_KEY="$(jq -r .SecretAccessKey <<<"${session}")" \
  AWS_SESSION_TOKEN="$(jq -r .SessionToken <<<"${session}")" \
  CLANKER_CORE_URL="http://host.docker.internal:${port}" \
  "${work}/bin/clanker" up --cloud aws --env "${env_name}" --demo=false --fake-aws \
  --addr "127.0.0.1:${port}" --source "${work}/source" >"${work}/up.log" 2>&1 &
core=$!
cd "${repo}"
for attempt in $(seq 1 30); do
  if curl -fs -o /dev/null "http://127.0.0.1:${port}/healthz"; then break; fi
  if [ "${attempt}" = 30 ] || ! kill -0 "${core}" 2>/dev/null; then
    tail -20 "${work}/up.log"
    echo "FAILED: the core did not start; see ${work}/up.log"
    exit 1
  fi
  sleep 1
done
grep -q "settings read from Parameter Store.*CLANKER_AWS_RUNNER" "${work}/up.log" ||
  fail "the core did not read its settings from the emulator"

# sign_in signs the cookie jar $2 in as $1 and prints the role of the signed-in user.
sign_in() {
  curl -fs -X POST "${idp}/person?email=$1&verified=true"
  curl -s -o /dev/null -L -c "$2" -b "$2" "${base}/auth/login"
  curl -s -b "$2" "${base}/api/v1/me" | jq -r .role
}

# wait_item waits until the first work item is in one of the states $1 (a pattern of
# grep -E), at most $2 seconds, and prints the state.
wait_item() {
  local state=""
  for _ in $(seq 1 $(($2 / 10))); do
    state="$(sql "SELECT state FROM work_items WHERE id = 'WI-0001'")"
    if grep -Eqx "$1" <<<"${state}"; then
      echo "${state}"
      return 0
    fi
    sleep 10
  done
  echo "${state}"
  return 1
}

echo "== the blank-slate work item plans 10-network in a runner task"
domain="src-${env_name}-idp.emulator-check.example.com"
if ! state="$(wait_item 'AwaitingApproval|Failed' 600)" || [ "${state}" != AwaitingApproval ]; then
  sql "SELECT layer, kind, status, right(log, 1500) FROM jobs ORDER BY id DESC LIMIT 1"
  echo "FAILED: WI-0001 is ${state}, not AwaitingApproval"
  exit 1
fi
facts="$(sql "SELECT facts FROM plans WHERE work_item = 'WI-0001' AND layer = '10-network'")"
[ "$(jq -c '[.add, .change, .destroy, .outputs]' <<<"${facts}")" = \
  '[0,0,0,["image_registry","network_id","private_subnet_ids","public_subnet_ids"]]' ] ||
  fail "the plan of 10-network does not only read the network of the account: ${facts}"
task="$(jq -cs '[.[] | select(.action == "RunTask")][0].detail' "${work}/record.jsonl")"
[ "$(jq -r '.task_definition + " " + .launch_type' <<<"${task}")" = \
  "$(jq -r .task_definition <<<"${runner_setting}") FARGATE" ] ||
  fail "the runner task is not the one of CLANKER_AWS_RUNNER: ${task}"

echo "== two approvers approve; 10-network and 20-cluster are applied, 30-data fails"
for person in admin approver; do
  [ "$(sign_in "${person}@${domain}" "${work}/${person}.jar")" = "${person}" ] ||
    fail "the ${person} of the home stack could not sign in"
  [ "$(curl -s -o /dev/null -w '%{http_code}' -b "${work}/${person}.jar" \
    -H 'Content-Type: application/json' -d '{"decision": "approve"}' \
    "${base}/api/v1/work-items/WI-0001/decision")" = 200 ] || fail "the ${person} could not approve"
done
state="$(wait_item 'Done|Failed|Rejected' 1800)" || true
jobs="$(sql "SELECT layer || ' ' || kind || ' ' || status FROM jobs ORDER BY id")"
while IFS= read -r line; do echo "  ${line}"; done <<<"${jobs}"
want_jobs="10-network plan succeeded
10-network apply succeeded
20-cluster plan succeeded
20-cluster apply succeeded
30-data plan succeeded
30-data apply failed"
if [ "${state}" = Done ]; then
  echo "NOTICE: the blank-slate work item is Done. The emulator closed its gaps: update the check"
elif [ "${jobs}" != "${want_jobs}" ]; then
  fail "the jobs of WI-0001 are not the expected ones"
else
  apply_log="$(sql "SELECT log FROM jobs WHERE layer = '30-data' AND kind = 'apply'")"
  grep -q "could not find the requested resource: /apis/storage.k8s.io/v1/storageclasses" \
    <<<"${apply_log}" || fail "30-data failed for another reason than the storage classes"
fi
keys="$(q s3api list-objects-v2 --bucket "${bucket}" --query 'Contents[].Key' | tr '\t' ' ')"
for layer in 10-network 20-cluster 30-data; do
  grep -q "${env_name}/${layer}.tfstate" <<<"${keys}" || fail "no state of ${layer} in the bucket"
done
[ "$(q eks describe-cluster --name "clanker-${env_name}" --query cluster.status)" = ACTIVE ] ||
  fail "20-cluster made no active EKS cluster"
# The plans and applies ran inside the scope. No job may have been refused by IAM, except
# for the subnet group of 30-data: the emulator tests the calls on a DB subnet group on the
# resource *, so the scope, which names the subnet group clanker-<env>, refuses them there.
refusals=""
while read -r id; do
  log="$(sql "SELECT log FROM jobs WHERE id = '${id}'")"
  pattern='AccessDenied|UnauthorizedOperation|not authorized to perform'
  if grep -E "${pattern}" <<<"${log}" | grep -q CreateDBSubnetGroup; then
    workaround "IAM refused rds:CreateDBSubnetGroup to a job: the emulator tests it on *"
  fi
  if grep -v CreateDBSubnetGroup <<<"${log}" | grep -Eq "${pattern}"; then
    refusals+="$(sql "SELECT layer || ' ' || kind FROM jobs WHERE id = '${id}'"); "
  fi
done < <(sql "SELECT id FROM jobs ORDER BY id")
[ -z "${refusals}" ] || fail "IAM refused a call of these jobs: ${refusals}"
q s3api head-bucket --bucket "clanker-${env_name}-backup-${account}" >/dev/null 2>&1 ||
  fail "30-data made no backup bucket"
roles="$(sql "SELECT DISTINCT data::json->>'role_arn' FROM events
  WHERE type = 'credential.issued' ORDER BY 1" | sed 's|.*/||')"
for want in planner applier-10-network applier-20-cluster applier-30-data; do
  grep -qx "clanker-${env_name}-${want}" <<<"${roles}" ||
    fail "no STS session of the role ${want}: $(tr '\n' ' ' <<<"${roles}")"
done

kill "${core}"
wait "${core}" 2>/dev/null || true
core=""
if grep -q "level=ERROR" "${work}/up.log"; then grep "level=ERROR" "${work}/up.log" | head -5; fi
while read -r token; do
  if grep -qF -- "${token}" "${work}/up.log"; then fail "a job token is in the log of the core"; fi
done <"${work}/tokens.txt"
if grep -qF -- "${team_tag}" "${work}/up.log"; then fail "a value of the account is in the log"; fi

echo "== the guard of the removal: a group of the home stack that lacks the tag is refused"
# A resource in the state without the tag of the environment stands for one that this
# environment did not create. The plan of the removal reads its tags back from the emulator.
foreign="$(q ec2 describe-security-groups --filters "Name=group-name,Values=clanker-${env_name}-core" \
  --query 'SecurityGroups[0].GroupId')"
aws ec2 delete-tags --resources "${foreign}" --tags "Key=clanker_env"
if with_s3_control "${work}/bin/clanker" uninstall --cloud aws --env "${env_name}" \
  --profile emulator --region "${region}" --source "${repo}" >"${work}/uninstall-refused.log" 2>&1; then
  fail "the removal destroyed a group without the tag of the environment"
fi
grep -q "the installer refused the plan of the home stack (removal), and nothing of it was applied" \
  "${work}/uninstall-refused.log" ||
  fail "the removal did not refuse its plan; see ${work}/uninstall-refused.log"
grep -q "it would delete aws_security_group.core (${foreign}), which does not carry the tag clanker_env" \
  "${work}/uninstall-refused.log" || fail "the refusal does not name the group ${foreign}"
q ec2 describe-security-groups --group-ids "${foreign}" --query 'SecurityGroups[0].GroupId' |
  grep -qx "${foreign}" || fail "the group ${foreign} is gone after the refusal"
grep "refused the plan" "${work}/uninstall-refused.log" | head -1 | cut -c1-240
aws ec2 create-tags --resources "${foreign}" --tags "Key=clanker_env,Value=${env_name}"

echo "== clanker uninstall --cloud aws, and a second run"
for run in 1 2; do
  if [ "${run}" = 2 ]; then
    # As after a first run that stopped at its last step: the record names the role of the
    # core, and the layers are gone (#204).
    jq --arg role "${core_role}" '.outputs.core_role_arn = $role' "${dir}/install.json" \
      >"${work}/install.json"
    cp "${work}/install.json" "${dir}/install.json"
  fi
  if ! with_s3_control "${work}/bin/clanker" uninstall --cloud aws --env "${env_name}" \
    --profile emulator --region "${region}" --source "${repo}" >"${work}/uninstall-${run}.log" 2>&1; then
    tail -20 "${work}/uninstall-${run}.log"
    fail "removal ${run} failed; see ${work}/uninstall-${run}.log"
  fi
  grep -q "The environment ${env_name} is removed" "${work}/uninstall-${run}.log" ||
    fail "removal ${run} did not report the removal"
  grep -q "^Nothing is left: no resource with the tag clanker_env=${env_name}" \
    "${work}/uninstall-${run}.log" || fail "removal ${run} did not end with a clean proof"
  if grep -q "^Left: " "${work}/uninstall-${run}.log"; then
    fail "removal ${run} found parts left: $(grep '^Left: ' "${work}/uninstall-${run}.log" | tr '\n' ' ')"
  fi
done
grep -q "No layer exists: the state bucket ${bucket} does not exist" "${work}/uninstall-2.log" ||
  fail "the second removal did not find that no layer exists"

echo "== what the emulator holds after the removal, besides the account before the installation"
# list prints what one call finds, one item to a line, or the call when it fails.
list() {
  aws "$@" --output json 2>/dev/null | jq -r '.[]?' || echo "error: aws $1 $2"
}
left="$(
  {
    list s3api list-buckets --query 'Buckets[].Name'
    list iam list-roles --query "Roles[?!starts_with(Path, '/aws-service-role/')].RoleName"
    list iam list-policies --scope Local --query 'Policies[].PolicyName'
    list iam list-instance-profiles --query 'InstanceProfiles[].InstanceProfileName'
    list ssm describe-parameters --query 'Parameters[].Name'
    list logs describe-log-groups --query 'logGroups[].logGroupName'
    list ecr describe-repositories --query 'repositories[].repositoryName'
    list ecs list-clusters --query clusterArns
    list ecs list-task-definitions --query taskDefinitionArns
    list eks list-clusters --query clusters
    list rds describe-db-instances --query 'DBInstances[].DBInstanceIdentifier'
    list elbv2 describe-load-balancers --query 'LoadBalancers[].LoadBalancerName'
    list elbv2 describe-target-groups --query 'TargetGroups[].TargetGroupName'
    list acm list-certificates --query 'CertificateSummaryList[].DomainName'
    list efs describe-file-systems --query 'FileSystems[].FileSystemId'
    list secretsmanager list-secrets --query 'SecretList[].Name'
    list kms list-aliases --query "Aliases[?!starts_with(AliasName, 'alias/aws/')].AliasName"
    list ec2 describe-instances --filters Name=instance-state-name,Values=pending,running,stopped \
      --query 'Reservations[].Instances[].InstanceId'
    list ec2 describe-launch-templates --query 'LaunchTemplates[].LaunchTemplateName'
    list ec2 describe-security-groups \
      --query "SecurityGroups[?GroupName!='default'].GroupName"
    list ec2 describe-images --owners self --query 'Images[].ImageId'
    list ec2 describe-snapshots --owner-ids self --query 'Snapshots[].SnapshotId'
    list ec2 describe-volumes --query 'Volumes[].VolumeId'
    list ec2 describe-network-interfaces --query 'NetworkInterfaces[].NetworkInterfaceId'
    list autoscaling describe-auto-scaling-groups --query 'AutoScalingGroups[].AutoScalingGroupName'
    list route53 list-resource-record-sets --hosted-zone-id "${zone}" \
      --query "ResourceRecordSets[?Type!='NS' && Type!='SOA'].Name"
  } | sort
)"
keys_left="$(aws kms list-keys --query 'Keys[].KeyId' --output json | jq -r '.[]' |
  while read -r id; do
    aws kms describe-key --key-id "${id}" --query \
      'KeyMetadata.[KeyManager, KeyState]' --output text | grep -v -e '^AWS' -e PendingDeletion || true
  done)"
if [ -n "${left}${keys_left}" ]; then
  fail "the emulator still holds: $(tr '\n' ' ' <<<"${left}${keys_left}")"
else
  echo "nothing is left"
fi

if [ "${failures}" -ne 0 ]; then
  echo "RESULT: ${failures} checks failed. The files are in ${work}"
  exit 1
fi
echo "RESULT: against AWS Emulator ${emulator_version}, the home stack applied in two phases," \
  "clanker bootstrap moved the state of 00-bootstrap into the bucket, the core read its" \
  "settings and got STS sessions with the role of its instance, the agent roles were refused" \
  "each change, deletion and data read of resources of another team or environment, the" \
  "blank-slate work item applied 10-network and 20-cluster in runner tasks and stopped at the" \
  "known gap of 30-data, the guard refused to destroy a group without the tag of the" \
  "environment, and two runs of clanker uninstall removed everything and proved that nothing" \
  "is left"
