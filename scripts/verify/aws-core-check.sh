#!/usr/bin/env bash
# Run the core in AWS mode against stand-ins for AWS on this machine, and let it deploy the
# first environment. No call goes to AWS.
#
# - scripts/verify/fakeaws serves Parameter Store, STS, ECS and Bedrock Converse. Its RunTask
#   runs the runner image with Docker, as Fargate runs a runner task. Its AssumeRole gets a
#   session of MinIO, so each job gets a session with a session token, as from STS. Its
#   Converse gives a fixed answer to the Explainer and to the Reviewer.
# - MinIO holds the state of the layers, with server-side encryption.
# - The stacks of layers 10 to 50 are the stand-in stacks of scripts/verify/fakeaws/fixture.
#   They use no provider. 10-network has no resource, like the real layer in its
#   existing-network mode. The cluster of 20-cluster is a stand-in for the API server of EKS
#   that fakeaws serves over TLS. It refuses every request and records its token.
# - The core gets every setting from the stand-in for Parameter Store, also the provider of
#   the model (Bedrock) and a model for each role. Its environment holds only the path, the
#   region and the address of the stand-in, and it starts with --fake-aws.
#
# The check starts the core once without the runner setting, which must stand by, and then
# with every setting. The first deployment must plan 10-network in a runner task and wait
# for approval, with the approval summary of the Explainer from Bedrock and the review of the
# Reviewer. The settings say CLANKER_T3_APPROVERS=1 and name no second approver, so the
# approval of the admin alone through the API must be enough, and every layer must be
# applied in runner tasks with STS sessions and state in the bucket. The variables of the
# collector must reach 40-platform. Then a debug session must reach the stand-in cluster
# with the kubeconfig of the broker and tokens of `clanker eks token` in the runner image,
# signed with the keys of the session of the debugger role.
# Last, a core with its own database and a 10-network whose plan fails as when AWS denies a
# call must read the reason of the denial from the stand-in for the IAM toolbox, with the
# keys of --fake-aws, and put it in the plan.failed event and at the end of the job log.
#
# Usage: scripts/verify/aws-core-check.sh
#
# It needs Docker Desktop, because a runner container reaches the core on this machine as
# host.docker.internal, and the AWS CLI v2, which reads the state from MinIO. It builds the
# runner image from the commit, unless RUNNER_IMAGE names an image that exists. It makes its own containers, network and image, and removes
# them at the end. It does not touch the local demo or kind.
set -euo pipefail

repo="$(cd "$(dirname "$0")/../.." && pwd)"
work="$(mktemp -d)"
# Free ports, so that two runs on one machine do not meet. The script fails when it finds none.
ports="$(python3 -I "${repo}/scripts/verify/free_ports.py" 4)"
{
  read -r port
  read -r idp_port
  read -r aws_port
  read -r kube_port
} <<<"${ports}"
base="http://localhost:${port}"
idp="http://127.0.0.1:${idp_port}"
aws="http://127.0.0.1:${aws_port}"
network="clanker-aws-check-$$"
minio="clanker-aws-check-minio-$$"
database="clanker-aws-check-db-$$"
# MinIO publishes no more images. This is the last MinIO build of Bitnami, which is frozen.
minio_image="bitnamilegacy/minio:2025.7.23-debian-12-r5"
minio_image="${minio_image}@sha256:6dabb4a2088c9a79908de3bc05f4586c23ad2182c8908e7e3acbf61c1467fb20"
minio_key="aws-check"
minio_secret="aws-check-secret-$$"
bucket="state"
region="us-east-1"
env_name="check"
# The core hides each secret in what it shows, and a secret shorter than 8 bytes wherever
# it stands as a whole word (#294). So no secret of the check may be a word of the texts
# that it reads, such as the name of the environment in an ARN of a denial (#361).
db_password="aws-check-db-password-$$"
client_secret="aws-check-client-secret-$$"
image="${RUNNER_IMAGE:-}"
own_image=""
# The values of the account are made up. The check looks for each one in the log of the core.
network_id="vpc-0a1b2c3d4e5f60718"
team_tag="check-team-value-$$"
core=""
provider=""
standin=""
failures=0

cleanup() {
  if [ -n "${core}" ]; then kill "${core}" 2>/dev/null || true; fi
  if [ -n "${provider}" ]; then kill "${provider}" 2>/dev/null || true; fi
  if [ -n "${standin}" ]; then
    kill "${standin}" 2>/dev/null || true
    wait "${standin}" 2>/dev/null || true
  fi
  docker rm -f "${database}" "${minio}" >/dev/null 2>&1 || true
  docker network rm "${network}" >/dev/null 2>&1 || true
  if [ -n "${own_image}" ]; then docker image rm "${own_image}" >/dev/null 2>&1 || true; fi
}
trap cleanup EXIT

fail() {
  echo "FAILED: $1"
  failures=$((failures + 1))
}

status() {
  curl -s -o /dev/null -w '%{http_code}' "$@"
}

# sql runs $1 in the database $2, by default clanker.
sql() {
  docker exec "${database}" psql -U postgres -d "${2:-clanker}" -At -c "$1"
}

# aws_cli runs the AWS CLI of this machine against MinIO, as the MinIO user. It reads no
# configuration and no credential of the person.
aws_cli() {
  env -i PATH="${PATH}" HOME="${work}" AWS_CONFIG_FILE=/dev/null \
    AWS_SHARED_CREDENTIALS_FILE=/dev/null AWS_EC2_METADATA_DISABLED=true \
    AWS_ACCESS_KEY_ID="${minio_key}" AWS_SECRET_ACCESS_KEY="${minio_secret}" \
    AWS_DEFAULT_REGION="${region}" AWS_ENDPOINT_URL="http://${minio_address}" aws "$@"
}

# sign_in signs the cookie jar $2 in as $1 and prints the role of the signed-in user. The
# source files of the check have no built dashboard, so the sign-in ends on a 404 page.
sign_in() {
  curl -fs -X POST "${idp}/person?email=$1&verified=true"
  curl -s -o /dev/null -L -c "$2" -b "$2" "${base}/auth/login"
  curl -s -b "$2" "${base}/api/v1/me" | jq -r .role
}

# start_core starts the core with the parameter path $1, the log file $2 and the source files
# $3, by default those of the stand-in stacks.
start_core() {
  env -i PATH=/usr/bin:/bin HOME="${work}/home-that-does-not-exist" TMPDIR="${work}/tmp" \
    CLANKER_PARAMETER_PATH="$1" AWS_REGION="${region}" CLANKER_TEST_AWS_ENDPOINT="${aws}" \
    "${work}/clanker" up --cloud aws --env "${env_name}" --demo=false --fake-aws \
    --addr "127.0.0.1:${port}" --source "${3:-${work}/source}" >"$2" 2>&1 &
  core=$!
  for _ in $(seq 1 30); do
    if curl -fs -o /dev/null "http://127.0.0.1:${port}/healthz"; then return 0; fi
    if ! kill -0 "${core}" 2>/dev/null; then break; fi
    sleep 1
  done
  echo "FAILED: the core did not start; see $2"
  tail -20 "$2"
  exit 1
}

stop_core() {
  kill "${core}"
  wait "${core}" 2>/dev/null || true
  core=""
}

# wait_state waits until the work item $1 is in the state $2, at most $3 seconds.
wait_state() {
  local state=""
  for _ in $(seq 1 $(($3 / 5))); do
    state="$(curl -fs -b "${work}/admin.jar" "${base}/api/v1/work-items/$1" | jq -r .work_item.state)"
    if [ "${state}" = "$2" ]; then return 0; fi
    case "${state}" in Failed | Rejected) break ;; esac
    sleep 5
  done
  echo "FAILED: $1 is in the state ${state}, not $2"
  sql "SELECT layer, kind, status, right(log, 1500) FROM jobs ORDER BY id DESC LIMIT 2"
  exit 1
}

echo "== build the core, the stand-ins and the runner image"
cd "${repo}"
if [ -n "$(git status --porcelain)" ]; then
  echo "the checkout has changes that are not committed; the runner image holds only committed files"
  exit 1
fi
go build -o "${work}/clanker" ./cmd/clanker
go build -o "${work}/fakeidp" ./scripts/verify/fakeidp
go build -o "${work}/fakeaws" ./scripts/verify/fakeaws
"${work}/fakeaws" cert "${work}/kube"
if [ -z "${image}" ]; then
  image="clanker-runner:aws-check-$$"
  own_image="${image}"
  make runner-image RUNNER_IMAGE="${image}" >"${work}/image.log" 2>&1 ||
    {
      tail -20 "${work}/image.log"
      exit 1
    }
fi

echo "== the source files, with the stand-in stacks as layers 10 to 50 of AWS"
mkdir "${work}/source" "${work}/cwd" "${work}/tmp" "${work}/tasks"
excludes=()
for stack in scripts/verify/fakeaws/fixture/*/; do
  excludes+=(":(exclude)platform/stacks/aws/$(basename "${stack}")")
done
git archive --format=tar HEAD platform runbooks apps/paperboat packs "${excludes[@]}" |
  tar -x -C "${work}/source"
for stack in scripts/verify/fakeaws/fixture/*/; do
  cp -R "${stack%/}" "${work}/source/platform/stacks/aws/"
done
# The generated file of each pack calls modules/shared/app; the stand-in module takes its place.
rm -r "${work}/source/platform/modules/shared/app"
cp -R scripts/verify/fakeaws/fixture/50-app/standin "${work}/source/platform/modules/shared/app"

echo "== MinIO with the bucket ${bucket}, and a database"
docker network create "${network}" >/dev/null
docker run -d --name "${minio}" --network "${network}" --network-alias minio \
  -p 127.0.0.1::9000 --env MINIO_ROOT_USER="${minio_key}" \
  --env MINIO_ROOT_PASSWORD="${minio_secret}" \
  --env MINIO_KMS_SECRET_KEY="aws-check:$(head -c 32 /dev/urandom | base64)" \
  "${minio_image}" >/dev/null
minio_address="$(docker port "${minio}" 9000/tcp | head -n 1)"
docker run -d --name "${database}" -p 127.0.0.1::5432 -e POSTGRES_PASSWORD="${db_password}" \
  -e POSTGRES_DB=clanker postgres:18.7 >/dev/null
db_address="$(docker port "${database}" 5432/tcp | head -n 1)"
for attempt in $(seq 1 30); do
  if aws_cli s3api create-bucket --bucket "${bucket}" >/dev/null 2>&1; then break; fi
  if [ "${attempt}" = 30 ]; then
    echo "FAILED: MinIO did not take the bucket"
    exit 1
  fi
  sleep 1
done
for _ in $(seq 1 60); do
  if docker exec "${database}" pg_isready -U postgres -d clanker >/dev/null 2>&1; then break; fi
  sleep 1
done

echo "== the settings in the stand-in for Parameter Store"
role="arn:aws:iam::111122223333:role/clanker-check"
identities="$(jq -n --arg role "${role}" '{planner: ($role + "/planner"),
  debugger: ($role + "/debugger"), runbook: ($role + "/runbook")} +
  (["10-network", "20-cluster", "30-data", "40-platform", "50-app"] |
    map({key: ("applier-" + .), value: ($role + "/applier-" + .)}) | from_entries)')"
bootstrap="$(jq -n --argjson identities "${identities}" --arg bucket "${bucket}" \
  --arg region "${region}" '{
  clanker_ttl: {sensitive: false, type: "string", value: "168"},
  evidence_bucket: {sensitive: false, type: "string", value: "evidence"},
  identities: {sensitive: false, type: ["map", "string"], value: $identities},
  permission_guard: {sensitive: false, type: "string",
    value: "arn:aws:iam::111122223333:policy/clanker-check/guard"},
  state_backend: {sensitive: false, type: ["object", {}], value: {bucket: $bucket,
    encrypt: "true", region: $region, use_lockfile: "true"}},
  workload_role_path: {sensitive: false, type: "string", value: "/clanker-check/workload/"}
}')"
runner='{"cluster": "clanker-check", "task_definition": "clanker-runner:1",
  "container": "runner", "subnets": ["subnet-0a1b2c3d4e5f60718"],
  "security_groups": ["sg-0a1b2c3d4e5f60718"]}'
variables="$(jq -n --arg network "${network_id}" --arg team "${team_tag}" \
  --arg endpoint "https://host.docker.internal:${kube_port}" \
  --arg ca "$(base64 <"${work}/kube/cert.pem" | tr -d '\n')" '{
  existing_network_id: $network,
  existing_private_subnet_ids: ["subnet-0a1b2c3d4e5f60718", "subnet-0f1e2d3c4b5a69788"],
  image_registry: "registry.example.com/check",
  required_tags: {team: $team, purpose: "aws-core-check"},
  operator_principal_arn: "arn:aws:iam::111122223333:role/check-operator",
  fake_cluster_endpoint: $endpoint, fake_cluster_ca_data: $ca}')"
jq -n --arg db "postgres://postgres:${db_password}@${db_address}/clanker?sslmode=disable" \
  --arg denied_db "postgres://postgres:${db_password}@${db_address}/denied?sslmode=disable" \
  --arg key "$("${repo}/scripts/verify/signing-key.sh")" --arg idp "${idp}" \
  --arg base "${base}" --arg core "http://host.docker.internal:${port}" \
  --arg bootstrap "${bootstrap}" --arg runner "${runner}" --arg variables "${variables}" \
  --arg discord "${aws}/hooks/discord" --arg client_secret "${client_secret}" '{
  CLANKER_DATABASE_URL: $db, CLANKER_SIGNING_KEY: $key, CLANKER_OIDC_ISSUER: $idp,
  CLANKER_OIDC_CLIENT_ID: "clanker", CLANKER_OIDC_CLIENT_SECRET: $client_secret,
  CLANKER_PUBLIC_URL: $base, CLANKER_ADMIN_EMAIL: "admin@example.com",
  CLANKER_T3_APPROVERS: "1", CLANKER_CORE_URL: $core, CLANKER_AWS_BOOTSTRAP: $bootstrap, CLANKER_AWS_RUNNER: $runner,
  CLANKER_AWS_LAYER_VARIABLES: $variables, CLANKER_DISCORD_WEBHOOK: $discord,
  CLANKER_LLM_PROVIDER: "bedrock", CLANKER_LLM_MODEL: "global.anthropic.claude-sonnet-5-5",
  CLANKER_LLM_MODEL_EXPLAINER: "us.anthropic.claude-haiku-5-5"} |
  {"/src/check": ., "/src/standby": del(.CLANKER_AWS_RUNNER),
    "/src/denied": (.CLANKER_DATABASE_URL = $denied_db)}' >"${work}/parameters.json"

echo "== start the stand-ins"
"${work}/fakeidp" --addr "127.0.0.1:${idp_port}" >"${work}/idp.log" 2>&1 &
provider=$!
"${work}/fakeaws" --addr "127.0.0.1:${aws_port}" --parameters "${work}/parameters.json" \
  --record "${work}/record.jsonl" --tokens "${work}/tokens.txt" --logs "${work}/tasks" \
  --image "${image}" --network "${network}" --minio "http://${minio_address}" \
  --minio-access-key "${minio_key}" --minio-secret-key "${minio_secret}" \
  --kube-addr "127.0.0.1:${kube_port}" --kube-cert "${work}/kube/cert.pem" \
  --kube-key "${work}/kube/key.pem" >"${work}/fakeaws.log" 2>&1 &
standin=$!
for _ in $(seq 1 30); do
  if curl -fs -o /dev/null "${idp}/.well-known/openid-configuration" &&
    [ "$(status "${aws}/hooks/ready")" = 200 ]; then break; fi
  sleep 1
done
cd "${work}/cwd"

echo "== without the runner setting the core stands by and names the setting"
start_core /src/standby "${work}/standby.log"
sleep 3
stop_core
grep -q 'stands by.*reason="set CLANKER_AWS_RUNNER"' "${work}/standby.log" ||
  fail "the core without CLANKER_AWS_RUNNER did not stand by and name the setting"
[ "$(sql "SELECT count(*) FROM work_items")" = 0 ] ||
  fail "the core that stands by made a work item"

echo "== with every setting the core plans 10-network in a runner task"
start_core /src/check "${work}/up.log"
if [ "$(sign_in admin@example.com "${work}/admin.jar")" != admin ]; then
  echo "FAILED: the admin could not sign in; see ${work}/up.log and ${work}/idp.log"
  exit 1
fi
item="$(curl -fs -b "${work}/admin.jar" "${base}/api/v1/work-items" | jq -r '.[0].id')"
if [ -z "${item}" ] || [ "${item}" = null ]; then
  echo "FAILED: the core made no work item"
  exit 1
fi
wait_state "${item}" AwaitingApproval 600
detail="$(curl -fs -b "${work}/admin.jar" "${base}/api/v1/work-items/${item}" | jq .work_item)"
echo "${item}: $(jq -r '"\(.title), tier \(.tier) by \(.tier_rule), layers \(.layers | join(" "))"' <<<"${detail}")"
[ "$(jq -r '.layers | join(" ")' <<<"${detail}")" = "10-network 20-cluster 30-data 40-platform 50-app" ] ||
  fail "the first deployment does not have the layers 10 to 50"
[ "$(jq -r .tier <<<"${detail}")" = T3 ] || fail "the first deployment is not tier T3"
facts="$(sql "SELECT facts FROM plans WHERE work_item = '${item}' AND layer = '10-network'")"
[ "$(jq -c '[.add, .change, .destroy, .outputs]' <<<"${facts}")" = \
  '[0,0,0,["image_registry","network_id","private_subnet_ids","state_location"]]' ] ||
  fail "the plan of 10-network does not change only its outputs: ${facts}"

echo "== the calls to the stand-in for AWS"
record="${work}/record.jsonl"
[ "$(jq -s '[.[] | select(.service == "ssm")] | length' "${record}")" -ge 4 ] ||
  fail "the core did not read Parameter Store page by page at each start"
[ "$(jq -s '[.[] | select(.service != "webhook" and .service != "kube" and
  .access_key != "fake-aws")] | length' "${record}")" = 0 ] ||
  fail "a call to the stand-in was not signed with the keys of --fake-aws"
plan_session="$(jq -cs '[.[] | select(.action == "AssumeRole")][0].detail' "${record}")"
[ "$(jq -r '.role_arn + " " + .tags.clanker_layer + " " + .tags.clanker_env' <<<"${plan_session}")" = \
  "${role}/planner 10-network ${env_name}" ] ||
  fail "the first STS session is not a planner session for 10-network: ${plan_session}"
task="$(jq -cs '[.[] | select(.action == "RunTask")][0].detail' "${record}")"
[ "$(jq -r '[.cluster, .task_definition, .launch_type, .assign_public_ip, .container,
  .started_by, .core_url, .tags.clanker_env, (.environment_names | sort | join(","))] |
  join(" ")' <<<"${task}")" = "clanker-check clanker-runner:1 FARGATE DISABLED runner clanker \
http://host.docker.internal:${port} ${env_name} CLANKER_CORE_URL,CLANKER_JOB_TOKEN" ] ||
  fail "the runner task is not what CLANKER_AWS_RUNNER says: ${task}"
plan_log="$(sql "SELECT log FROM jobs WHERE work_item = '${item}' AND layer = '10-network' AND kind = 'plan'")"
grep -q -- "-backend-config=key=${env_name}/10-network.tfstate" <<<"${plan_log}" ||
  fail "the plan job did not use the state key of its layer"

echo "== the Explainer and the Reviewer called Bedrock with the role of the core"
converse="$(jq -rs '[.[] | select(.service == "bedrock") | .detail.role + ": " +
  .detail.model] | unique | join(", ")' "${record}")"
[ "${converse}" = "Explainer role: us.anthropic.claude-haiku-5-5, Reviewer role: \
global.anthropic.claude-sonnet-5-5" ] ||
  fail "the Explainer and the Reviewer did not call Bedrock with their models: ${converse}"
[ "$(jq -cs '[.[] | select(.service == "bedrock") | .detail.max_tokens] | unique' \
  "${record}")" = "[16000]" ] || fail "a Converse call did not ask for 16000 tokens"
calls="$(sql "SELECT DISTINCT role || ' ' || model || ' ' || mode || ' ' || prompt_tokens || ' ' ||
  completion_tokens || ' ' || round(cost_usd::numeric, 6) FROM agent_calls ORDER BY 1")"
want_calls="explainer us.anthropic.claude-haiku-5-5 bedrock 1000 100 0.000165
reviewer global.anthropic.claude-sonnet-5-5 bedrock 1000 100 0.003000"
[ "${calls}" = "${want_calls}" ] ||
  fail "the records of the model calls do not name Bedrock, the models and the cost: ${calls}"
[ "$(sql "SELECT data FROM events WHERE type = 'agent.explained' AND work_item = '${item}'
  LIMIT 1" | jq -r '.mode + " " + .model')" = "bedrock us.anthropic.claude-haiku-5-5" ] ||
  fail "the approval summary of ${item} is not from the Explainer on Bedrock"

echo "== the admin alone approves, as CLANKER_T3_APPROVERS says; every layer is applied"
[ "$(curl -fs -b "${work}/admin.jar" "${base}/api/v1/work-items/${item}" | jq .approvers_required)" = 1 ] ||
  fail "the first deployment does not need exactly one approver with CLANKER_T3_APPROVERS=1"
decision="$(curl -fs -b "${work}/admin.jar" -H 'Content-Type: application/json' \
  -d '{"decision": "approve"}' "${base}/api/v1/work-items/${item}/decision" | jq -r .state)"
[ "${decision}" = Approved ] || fail "${item} is ${decision} after the approval of the admin, want Approved"
wait_state "${item}" Done 1200
echo "${item} is Done"

echo "== the state in the bucket"
keys="$(aws_cli s3api list-objects-v2 --bucket "${bucket}" --query 'Contents[].Key' --output text)"
want="${env_name}/10-network.tfstate	${env_name}/20-cluster.tfstate	${env_name}/30-data.tfstate	"
want+="${env_name}/40-platform.tfstate	${env_name}/50-app.tfstate"
[ "${keys}" = "${want}" ] || fail "the bucket must hold the state of each layer and no lock: ${keys}"
[ "$(aws_cli s3api head-object --bucket "${bucket}" --key "${env_name}/10-network.tfstate" \
  --query ServerSideEncryption --output text)" = AES256 ] ||
  fail "the state of 10-network is not encrypted"
network_state="$(aws_cli s3 cp "s3://${bucket}/${env_name}/10-network.tfstate" -)"
[ "$(jq -r '.outputs.network_id.value' <<<"${network_state}")" = "${network_id}" ] ||
  fail "the state of 10-network does not hold the network of the account"
[ "$(jq -c '.outputs.private_subnet_ids.value' <<<"${network_state}")" = \
  '["subnet-0a1b2c3d4e5f60718","subnet-0f1e2d3c4b5a69788"]' ] ||
  fail "the list of subnets did not reach 10-network as a list"
cluster_state="$(aws_cli s3 cp "s3://${bucket}/${env_name}/20-cluster.tfstate" -)"
[ "$(jq -c '[.outputs.network_id.value, .outputs.required_tag_keys.value]' <<<"${cluster_state}")" = \
  "[\"${network_id}\",[\"purpose\",\"team\"]]" ] ||
  fail "20-cluster did not read 10-network from the bucket or did not get the map of tags"
[ "$(sql "SELECT outputs FROM layer_outputs WHERE env = '${env_name}' AND layer = '10-network'" |
  jq -r .network_id)" = "${network_id}" ] ||
  fail "the outputs of 10-network did not reach layer_outputs"

echo "== the sessions, the tasks and the notifications"
sessions="$(jq -s '[.[] | select(.action == "AssumeRole")] | length' "${record}")"
tasks="$(jq -s '[.[] | select(.action == "RunTask")] | length' "${record}")"
issued="$(sql "SELECT count(*) FROM events WHERE type = 'credential.issued'")"
echo "${sessions} STS sessions, ${tasks} runner tasks, ${issued} credential.issued events"
[ "${tasks}" = 10 ] || fail "want a plan task and an apply task for each of 5 layers"
if [ "${sessions}" != 10 ] || [ "${issued}" != 10 ]; then
  fail "want one STS session and one credential.issued event for each job"
fi
own_roles="$(jq -s --arg role "${role}" '[.[] | select(.action == "AssumeRole") | .detail |
  select(.role_arn == ($role + "/applier-" + .tags.clanker_layer))] | length' "${record}")"
[ "${own_roles}" = 5 ] || fail "want the apply of each layer in a session of its own applier role"
[ "$(sql "SELECT count(*) FROM work_items")" = 1 ] ||
  fail "the core made more than the first work item: $(sql "SELECT id, title FROM work_items")"
failed="$(sql "SELECT type || ': ' || summary FROM events WHERE type LIKE '%.failed'")"
[ -z "${failed}" ] || fail "failures in the audit log: ${failed}"
[ "$(sql "SELECT count(*) FROM deliveries WHERE channel = 'email' AND status <> 'skipped'")" = 0 ] ||
  fail "the core sent email with no CLANKER_SMTP_ADDR"
links="$(jq -rs '[.[] | select(.service == "webhook") | .detail.body] | join("\n")' "${record}")"
grep -q "${base}/work/${item}" <<<"${links}" ||
  fail "no Discord message has a link to ${base}/work/${item}"
if grep -q "127.0.0.1:${port}" <<<"${links}"; then fail "a Discord message links to the listen address"; fi

echo "== the variables of the collector in 40-platform"
platform="$(sql "SELECT outputs FROM layer_outputs WHERE env = '${env_name}' AND layer = '40-platform'")"
collector_token="$(sql "SELECT value FROM kv WHERE key = 'collector.token.${env_name}'")"
[ "$(jq -r .collector_endpoint <<<"${platform}")" = "${base}/otlp" ] ||
  fail "40-platform did not get the public URL of the core as the endpoint of the collector"
token_sha256="$(printf '%s' "${collector_token}" | shasum -a 256 | cut -d ' ' -f 1)"
if [ -z "${collector_token}" ] ||
  [ "$(jq -r .collector_token_sha256 <<<"${platform}")" != "${token_sha256}" ]; then
  fail "40-platform did not get the collector token of the environment"
fi

echo "== a debug session reads the stand-in cluster with the session of the debugger"
# The core answers with the work item at once and runs the session in the background. The
# transcript is the log of the debug job of the work item.
debug_item="$(curl -fs -b "${work}/admin.jar" -H 'Content-Type: application/json' \
  -d "{\"env\": \"${env_name}\", \"reason\": \"aws-core-check\"}" \
  "${base}/api/v1/debug-sessions" | jq -r .id)" || true
if [ -z "${debug_item}" ] || [ "${debug_item}" = null ]; then
  echo "FAILED: the core did not start the debug session"
  exit 1
fi
wait_state "${debug_item}" Done 300
debug_job="$(curl -fs -b "${work}/admin.jar" "${base}/api/v1/work-items/${debug_item}" |
  jq -r '.jobs[] | select(.kind == "debug") | .id')"
transcript="$(curl -fs -b "${work}/admin.jar" "${base}/api/v1/jobs/${debug_job}/log" |
  jq -r .log)"
# kubectl shows the refusal of the stand-in as "Forbidden" with no message.
grep -q "Error from server (Forbidden)" <<<"${transcript}" ||
  fail "the transcript of ${debug_item} does not show the stand-in cluster: ${transcript}"
debug_session="$(jq -cs '[.[] | select(.action == "AssumeRole" and
  .detail.tags.clanker_layer == "debug")] | last | .detail' "${record}")"
[ "$(jq -r .role_arn <<<"${debug_session}")" = "${role}/debugger" ] ||
  fail "the debug session did not get a session of the debugger role: ${debug_session}"
kube_tokens="$(jq -cs '[.[] | select(.service == "kube") | .detail.token]' "${record}")"
echo "$(jq length <<<"${kube_tokens}") requests reached the stand-in cluster"
[ "$(jq length <<<"${kube_tokens}")" -gt 0 ] || fail "kubectl did not reach the stand-in cluster"
[ "$(jq -r --arg key "$(jq -r .access_key_id <<<"${debug_session}")" --arg region "${region}" \
  '[.[] | select(.access_key_id != $key or .region != $region or .service != "sts" or
    .action != "GetCallerIdentity" or (.has_session_token | not) or
    (.signed_headers | split(";") | index("x-k8s-aws-id") == null))] | length' \
  <<<"${kube_tokens}")" = 0 ] ||
  fail "a token is not from clanker eks token with the debugger session: ${kube_tokens}"
[ "$(sql "SELECT data FROM events WHERE type = 'credential.issued' ORDER BY seq DESC LIMIT 1" |
  jq -r .cluster)" = "${env_name}-cluster" ] ||
  fail "the credential of the debug session does not name the cluster of 20-cluster"

stop_core
echo "== the log of the core"
if grep -q "level=ERROR" "${work}/up.log" "${work}/standby.log"; then
  fail "error lines in the log of the core; see ${work}/up.log"
fi
while read -r token; do
  if grep -qF -- "${token}" "${work}/up.log"; then fail "a job token is in the log of the core"; fi
done <"${work}/tokens.txt"
if [ -n "${collector_token}" ] && grep -qF -- "${collector_token}" "${work}/up.log"; then
  fail "the collector token is in the log of the core"
fi
for value in "${network_id}" "${team_tag}"; do
  if grep -qF -- "${value}" "${work}/up.log"; then fail "a value of the account is in the log"; fi
done
if [ -n "$(ls -A "${work}/cwd")" ]; then fail "files in the working directory of the core"; fi
if [ -n "$(ls -A "${work}/tmp")" ]; then fail "files in the temporary directory of the core"; fi
if [ -e "${work}/home-that-does-not-exist" ]; then fail "the core made its home directory"; fi

echo "== a plan that AWS denies ends with the reason of the denial"
# The ID is the one whose details the stand-in gives (scripts/verify/fakeaws/toolbox.go). The
# link of the console names us-east-1, as for a denial of IAM.
denied_id="c0r1e2d3e4n5i6a7l8c9h0e1c"
cp -R "${work}/source" "${work}/denied-source"
cat >>"${work}/denied-source/platform/stacks/aws/10-network/main.tf" <<EOF

resource "terraform_data" "denied" {
  lifecycle {
    precondition {
      condition     = var.env_name == ""
      error_message = "creating IAM Role (clanker-check-efs-csi): operation error IAM: CreateRole, https response error StatusCode: 403, api error AccessDenied: User: arn:aws:sts::111122223333:assumed-role/clanker-check-applier-10-network/WI-0001 is not authorized to perform: iam:TagRole on resource: arn:aws:iam::111122223333:role/clanker-workload/check/clanker-check-efs-csi with an explicit deny in an identity-based policy: arn:aws:iam::111122223333:policy/clanker-check-scope. Go to https://us-east-1.console.aws.amazon.com/iam/home?region=us-east-1#/authorization-details/${denied_id} for complete details, or call the GetRequestAuthorizationDetails API with the following authorization id: ${denied_id}"
    }
  }
}
EOF
sql "CREATE DATABASE denied" >/dev/null
start_core /src/denied "${work}/denied.log" "${work}/denied-source"
if [ "$(sign_in admin@example.com "${work}/admin.jar")" != admin ]; then
  echo "FAILED: the admin could not sign in to the core of the denial; see ${work}/denied.log"
  exit 1
fi
denied_item="$(curl -fs -b "${work}/admin.jar" "${base}/api/v1/work-items" | jq -r '.[0].id')"
wait_state "${denied_item}" Failed 600
# The dashboard reads the reasons from the events of the work item and from the job log.
denied_detail="$(curl -fs -b "${work}/admin.jar" "${base}/api/v1/work-items/${denied_item}")"
denials="$(jq -r '[.events[] | select(.type == "plan.failed")] | last | .data.denials[0] // ""' \
  <<<"${denied_detail}")"
for want in "AWS refused iam:TagRole (authorization ${denied_id} in us-east-1):" \
  "  allowed: iam:CreateRole on arn:aws:iam::111122223333:role/clanker-workload/check/clanker-check-efs-csi" \
  "    denied by statement TheTagOfTheEnvironmentStaysOnRoles of the identity-based policy clanker-check-scope attached to role/clanker/clanker-check-applier-10-network" \
  "  tags of the resource (aws:ResourceTag): clanker_env=check"; do
  grep -qF -- "${want}" <<<"${denials}" || fail "the reason of the denial lacks: ${want}"
done
if grep -qF "198.51.100.77" <<<"${denials}"; then fail "the reason of the denial shows the source address"; fi
denied_job="$(jq -r '.jobs[] | select(.kind == "plan" and .layer == "10-network") | .id' \
  <<<"${denied_detail}")"
denied_log="$(curl -fs -b "${work}/admin.jar" "${base}/api/v1/jobs/${denied_job}/log" | jq -r .log)"
grep -q "^Why the cloud denied access:" <<<"${denied_log}" ||
  fail "the log of the failed plan does not end with the reason of the denial: ${denied_log: -2000}"
toolbox="$(jq -cs '[.[] | select(.service == "iam-toolbox") | [.access_key, .detail.id,
  .detail.region]]' "${record}")"
[ "${toolbox}" = "[[\"fake-aws\",\"${denied_id}\",\"us-east-1\"]]" ] ||
  fail "the core did not read the details of the denial once with its keys in us-east-1: ${toolbox}"
stop_core

if [ "${failures}" -ne 0 ]; then
  echo "RESULT: ${failures} checks failed. The files are in ${work}"
  exit 1
fi
echo "RESULT: the core on AWS read its settings from Parameter Store, explained and" \
  "reviewed the first deployment with Bedrock, planned 10-network in" \
  "a runner task with an STS session and S3 state, applied layers 10 to 50 after the one" \
  "approval that CLANKER_T3_APPROVERS=1 asks for, with the variables of the collector, ran a debug session against the" \
  "stand-in cluster with the kubeconfig of the broker and the session of the debugger, and explained a denied plan" \
  "with the details of the stand-in for the IAM toolbox"
