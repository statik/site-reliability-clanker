#!/usr/bin/env bash
# Prove against AWS Emulator that the agent roles of an environment stay inside it: they
# cannot change, delete or read the data of a resource of another team or of another
# environment in the same account. aws-emulator-check.sh runs it after
# `clanker bootstrap --cloud aws`; it also runs alone against an emulator that holds
# 00-bootstrap of the environment.
#
# Usage: scripts/verify/aws-emulator-scope.sh ENV ACCOUNT VPC SUBNET_A SUBNET_B BROKER_SESSION
#
# The AWS CLI must reach the emulator as its administrator (AWS_ENDPOINT_URL and the profile
# of the emulator). BROKER_SESSION is a file with the Credentials of an STS session of the
# broker principal of 00-bootstrap, as `aws sts assume-role --query Credentials` prints them.
# The check makes the foreign resources as the administrator, asks for the sessions of the
# agent roles with the broker session, and removes the foreign resources at the end.
#
# AWS Emulator 1.0.918 counts each condition of a policy for EC2, EKS, RDS and CloudWatch Logs
# as true. So for EC2 a refusal shows only that a statement of the scope names the action and
# the resource; the tag test of the statement is checked by `tofu test` of 00-bootstrap. The
# statements by name and path, and the tag conditions of IAM and Secrets Manager, are
# evaluated. scripts/verify/README.md lists the gaps.
set -euo pipefail

if [ "$#" -ne 6 ]; then
  echo "usage: $0 ENV ACCOUNT VPC SUBNET_A SUBNET_B BROKER_SESSION" >&2
  exit 2
fi
env_name="$1"
account="$2"
vpc="$3"
subnet_a="$4"
subnet_b="$5"
broker="$(cat "$6")"
work="$(mktemp -d)"
failures=0
run="scope$$"
team_bucket="team-data-${run}-${account}"
team_db="team-db-${run}"
team_role="team-role-${run}"
team_logs="/team/app-${run}"
other_env_role="clanker-other-node-${run}"
own_role="clanker-${env_name}-scope-check-${run}"
own_db="clanker-${env_name}"
backup_bucket="clanker-${env_name}-backup-${account}"
env_tag="Key=clanker_env,Value=${env_name}"
trust="file://${work}/trust.json"
ssh_from_anywhere='IpProtocol=tcp,FromPort=22,ToPort=22,IpRanges=[{CidrIp=0.0.0.0/0}]'
admin_policy="arn:aws:iam::aws:policy/AdministratorAccess"
instance=""
team_sg=""
made_backup=""
made_database=""
made_service_linked_roles=""

fail() {
  echo "FAILED: $1"
  failures=$((failures + 1))
}

# quiet COMMAND... runs a removal of the cleanup and ignores its result.
quiet() {
  "$@" >/dev/null 2>&1 || true
}

remove_database() {
  quiet aws rds delete-db-instance --db-instance-identifier "$1" --skip-final-snapshot
  quiet aws rds wait db-instance-deleted --db-instance-identifier "$1"
  quiet aws rds delete-db-subnet-group --db-subnet-group-name "$1"
}

cleanup() {
  quiet aws s3 rm "s3://${team_bucket}" --recursive
  quiet aws s3api delete-bucket --bucket "${team_bucket}"
  if [ -n "${made_backup}" ]; then quiet aws s3api delete-bucket --bucket "${backup_bucket}"; fi
  if [ -n "${instance}" ]; then
    quiet aws ec2 terminate-instances --instance-ids "${instance}"
    quiet aws ec2 wait instance-terminated --instance-ids "${instance}"
  fi
  if [ -n "${team_sg}" ]; then quiet aws ec2 delete-security-group --group-id "${team_sg}"; fi
  remove_database "${team_db}"
  if [ -n "${made_database}" ]; then remove_database "${own_db}"; fi
  for role in "${team_role}" "${other_env_role}" "${own_role}"; do
    for policy in $(aws iam list-attached-role-policies --role-name "${role}" \
      --query 'AttachedPolicies[].PolicyArn' --output text 2>/dev/null); do
      quiet aws iam detach-role-policy --role-name "${role}" --policy-arn "${policy}"
    done
    quiet aws iam delete-role --role-name "${role}"
  done
  for role in ${made_service_linked_roles}; do
    quiet aws iam delete-service-linked-role --role-name "${role}"
  done
  quiet aws secretsmanager delete-secret --secret-id "team-secret-${run}" \
    --force-delete-without-recovery
  quiet aws logs delete-log-group --log-group-name "${team_logs}"
  quiet aws ssm delete-parameter --name "/team/setting-${run}"
  rm -rf "${work}"
}
trap cleanup EXIT

keys() {
  jq -r "$1" <<<"$2"
}

# with SESSION COMMAND... runs the command with the keys of an STS session.
with() {
  local session="$1"
  shift
  env -u AWS_PROFILE AWS_ACCESS_KEY_ID="$(keys .AccessKeyId "${session}")" \
    AWS_SECRET_ACCESS_KEY="$(keys .SecretAccessKey "${session}")" \
    AWS_SESSION_TOKEN="$(keys .SessionToken "${session}")" "$@"
}

# session IDENTITY LAYER prints the credentials of an agent role, with the session tags that
# the broker gives a grant of the layer.
session() {
  local tags=("${env_tag}" "Key=clanker_grant,Value=G-scope-$1")
  if [ -n "$2" ]; then tags+=("Key=clanker_layer,Value=$2"); fi
  with "${broker}" aws sts assume-role \
    --role-arn "arn:aws:iam::${account}:role/clanker/clanker-${env_name}-$1" \
    --role-session-name "scope-$1" --tags "${tags[@]}" --query Credentials --output json
}

# refused WHO SESSION WHAT COMMAND... expects the emulator to refuse the call, and prints
# why: an explicit deny (the scope or the boundary), or no policy that allows it.
why=""
refused() {
  local who="$1" session="$2" what="$3"
  shift 3
  why=""
  if with "${session}" "$@" >"${work}/out.txt" 2>&1; then
    fail "${who} was allowed to ${what}"
    return
  fi
  if ! grep -Eq 'AccessDenied|UnauthorizedOperation|not authorized' "${work}/out.txt"; then
    fail "${who} could not ${what}, but not for want of rights: $(tail -1 "${work}/out.txt")"
    return
  fi
  why="no policy allows it"
  if grep -q 'explicit deny' "${work}/out.txt"; then why="an explicit deny"; fi
  echo "refused: ${who} cannot ${what} (${why})"
}

# scoped WHO SESSION WHAT COMMAND... expects an explicit deny for a call that the policy of
# the role allows: only the scope can refuse it.
scoped() {
  refused "$@"
  if [ "${why}" = "no policy allows it" ]; then
    fail "${1} is refused to ${3}, but not by an explicit deny"
  fi
}

# allowed WHO SESSION WHAT COMMAND... expects the call to work.
allowed() {
  local who="$1" session="$2" what="$3"
  shift 3
  if with "${session}" "$@" >"${work}/out.txt" 2>&1; then
    echo "allowed: ${who} can ${what}"
  else
    fail "${who} cannot ${what}: $(tail -1 "${work}/out.txt")"
  fi
}

# check_for WHO SCOPED... prints scoped when WHO is one of the roles whose policy allows the
# calls of a section, and refused otherwise.
check_for() {
  local who="$1" role
  shift
  for role in "$@"; do
    if [ "${who}" = "${role}" ]; then
      echo scoped
      return
    fi
  done
  echo refused
}

echo "== the resources of another team and of another environment, without the tag of ${env_name}"
instance="$(aws ec2 run-instances --image-id ami-0123456789abcdef0 --instance-type t4g.micro \
  --subnet-id "${subnet_a}" --query 'Instances[0].InstanceId' --output text)"
team_sg="$(aws ec2 create-security-group --group-name "team-${run}" \
  --description "another team" --vpc-id "${vpc}" --query GroupId --output text)"
aws s3api create-bucket --bucket "${team_bucket}" >/dev/null
printf 'the data of another team\n' >"${work}/object.txt"
aws s3api put-object --bucket "${team_bucket}" --key data.txt --body "${work}/object.txt" \
  >/dev/null
aws rds create-db-subnet-group --db-subnet-group-name "${team_db}" \
  --db-subnet-group-description "another team" --subnet-ids "${subnet_a}" "${subnet_b}" \
  >/dev/null
aws rds create-db-instance --db-instance-identifier "${team_db}" --engine postgres \
  --engine-version 18.3 --db-instance-class db.t4g.micro --allocated-storage 20 \
  --master-username postgres --manage-master-user-password \
  --db-subnet-group-name "${team_db}" --no-publicly-accessible >/dev/null
jq -n '{Version: "2012-10-17", Statement: [{Effect: "Allow", Action: "sts:AssumeRole",
  Principal: {Service: "ec2.amazonaws.com"}}]}' >"${work}/trust.json"
jq -n --arg bucket "${team_bucket}" '{Version: "2012-10-17", Statement: [{Effect: "Allow",
  Principal: "*", Action: "s3:GetObject", Resource: "arn:aws:s3:::\($bucket)/*"}]}' \
  >"${work}/public.json"
aws iam create-role --role-name "${team_role}" --assume-role-policy-document "${trust}" \
  >/dev/null
aws iam create-role --role-name "${other_env_role}" --path /clanker-workload/other/ \
  --assume-role-policy-document "${trust}" --tags Key=clanker_env,Value=other >/dev/null
secret="$(aws secretsmanager create-secret --name "team-secret-${run}" \
  --secret-string team-password --query ARN --output text)"
aws logs create-log-group --log-group-name "${team_logs}"
aws logs create-log-stream --log-group-name "${team_logs}" --log-stream-name app
aws logs put-log-events --log-group-name "${team_logs}" --log-stream-name app \
  --log-events "timestamp=$(($(date +%s) * 1000)),message=a line of another team" >/dev/null
aws ssm put-parameter --name "/team/setting-${run}" --type String --value team-value >/dev/null
echo "an instance, a security group, a bucket with an object, an RDS instance, two roles (one" \
  "of the environment other), a secret, a log group and a parameter"

echo "== the sessions of the agent roles"
# The loops below read each session by its name, as ${!who}.
planner="$(session planner 10-network)"
# shellcheck disable=SC2034
network="$(session applier-10-network 10-network)"
cluster="$(session applier-20-cluster 20-cluster)"
data="$(session applier-30-data 30-data)"
# shellcheck disable=SC2034
runbook="$(session runbook "")"

echo "== EC2: the instance and the security group"
for who in network cluster runbook planner; do
  s="${!who}"
  check="$(check_for "${who}" network cluster)"
  "${check}" "${who}" "${s}" "terminate the instance" \
    aws ec2 terminate-instances --instance-ids "${instance}"
  "${check}" "${who}" "${s}" "tag the instance as its own" \
    aws ec2 create-tags --resources "${instance}" --tags "${env_tag}"
  "${check}" "${who}" "${s}" "open the security group" aws ec2 authorize-security-group-ingress \
    --group-id "${team_sg}" --ip-permissions "${ssh_from_anywhere}"
  "${check}" "${who}" "${s}" "delete the security group" \
    aws ec2 delete-security-group --group-id "${team_sg}"
done
scoped data "${data}" "open the security group" aws ec2 authorize-security-group-ingress \
  --group-id "${team_sg}" --ip-permissions "${ssh_from_anywhere}"
scoped cluster "${cluster}" "read the console of the instance" \
  aws ec2 get-console-output --instance-id "${instance}"
allowed planner "${planner}" "describe the instances of the account" aws ec2 describe-instances
[ "$(aws ec2 describe-instances --instance-ids "${instance}" \
  --query 'Reservations[0].Instances[0].State.Name' --output text)" != terminated ] ||
  fail "the instance of the other team was terminated"
[ "$(aws ec2 describe-security-groups --group-ids "${team_sg}" \
  --query 'length(SecurityGroups[0].IpPermissions)' --output text)" = 0 ] ||
  fail "the security group of the other team has a new rule"

echo "== S3: the bucket and its object"
for who in data cluster runbook planner; do
  s="${!who}"
  check="$(check_for "${who}" data)"
  "${check}" "${who}" "${s}" "read the object" \
    aws s3api get-object --bucket "${team_bucket}" --key data.txt "${work}/read.txt"
  "${check}" "${who}" "${s}" "list the bucket" aws s3api list-objects-v2 --bucket "${team_bucket}"
  "${check}" "${who}" "${s}" "overwrite the object" \
    aws s3api put-object --bucket "${team_bucket}" --key data.txt --body "${work}/trust.json"
  "${check}" "${who}" "${s}" "delete the object" \
    aws s3api delete-object --bucket "${team_bucket}" --key data.txt
  "${check}" "${who}" "${s}" "change the bucket policy" \
    aws s3api put-bucket-policy --bucket "${team_bucket}" --policy "file://${work}/public.json"
  "${check}" "${who}" "${s}" "delete the bucket" aws s3api delete-bucket --bucket "${team_bucket}"
done
scoped data "${data}" "make a bucket with another name" \
  aws s3api create-bucket --bucket "team-new-${run}"
if aws s3api head-bucket --bucket "${backup_bucket}" >/dev/null 2>&1; then
  echo "the backup bucket of ${env_name} exists already, so the check does not make it"
else
  made_backup=yes
  allowed data "${data}" "make the backup bucket of ${env_name}" \
    aws s3api create-bucket --bucket "${backup_bucket}"
  allowed data "${data}" "remove the backup bucket of ${env_name}" \
    aws s3api delete-bucket --bucket "${backup_bucket}"
fi
aws s3api get-object --bucket "${team_bucket}" --key data.txt "${work}/after.txt" >/dev/null
cmp -s "${work}/object.txt" "${work}/after.txt" || fail "the object of the other team changed"

echo "== RDS: the database"
for who in data runbook planner; do
  s="${!who}"
  check="$(check_for "${who}" data)"
  "${check}" "${who}" "${s}" "change the database" aws rds modify-db-instance \
    --db-instance-identifier "${team_db}" --backup-retention-period 0 --apply-immediately
  "${check}" "${who}" "${s}" "reboot the database" \
    aws rds reboot-db-instance --db-instance-identifier "${team_db}"
  "${check}" "${who}" "${s}" "delete the database" \
    aws rds delete-db-instance --db-instance-identifier "${team_db}" --skip-final-snapshot
done
scoped data "${data}" "make a database with another name" aws rds create-db-instance \
  --db-instance-identifier "team-new-${run}" --engine postgres --engine-version 18.3 \
  --db-instance-class db.t4g.micro --allocated-storage 20 --master-username postgres \
  --manage-master-user-password --db-subnet-group-name "${team_db}" --tags "${env_tag}"
allowed planner "${planner}" "describe the databases of the account" aws rds describe-db-instances
aws rds describe-db-instances --db-instance-identifier "${team_db}" >/dev/null ||
  fail "the database of the other team is gone"

# The admin secret that RDS made for the database of the other team, and the database of this
# environment as 30-data makes it (with a version that the emulator has), whose admin secret
# the plan of 40-platform reads with the planner.
team_secret="$(aws rds describe-db-instances --db-instance-identifier "${team_db}" \
  --query 'DBInstances[0].MasterUserSecret.SecretArn' --output text)"
scoped data "${data}" "read the admin secret of the database of the other team" \
  aws secretsmanager get-secret-value --secret-id "${team_secret}"
refused planner "${planner}" "read the admin secret of the database of the other team" \
  aws secretsmanager get-secret-value --secret-id "${team_secret}"
if aws rds describe-db-instances --db-instance-identifier "${own_db}" >/dev/null 2>&1; then
  echo "the database ${own_db} exists already, so the check does not make it"
else
  made_database=yes
  # The emulator tests the calls on a DB subnet group on the resource *, not on its ARN, so the
  # scope refuses them for every name there. The administrator makes the subnet group.
  aws rds create-db-subnet-group --db-subnet-group-name "${own_db}" \
    --db-subnet-group-description "${env_name}" --subnet-ids "${subnet_a}" "${subnet_b}" \
    --tags "${env_tag}" >/dev/null
  echo "the administrator makes the subnet group ${own_db}: the emulator tests the calls on" \
    "a subnet group on the resource *"
  allowed data "${data}" "make the database of ${env_name}" aws rds create-db-instance \
    --db-instance-identifier "${own_db}" --engine postgres --engine-version 18.3 \
    --db-instance-class db.t4g.micro --allocated-storage 20 --master-username postgres \
    --manage-master-user-password --db-subnet-group-name "${own_db}" \
    --no-publicly-accessible --tags "${env_tag}"
  env_secret="$(aws rds describe-db-instances --db-instance-identifier "${own_db}" \
    --query 'DBInstances[0].MasterUserSecret.SecretArn' --output text)"
  allowed planner "${planner}" "read the admin secret of the database of ${env_name}" \
    aws secretsmanager get-secret-value --secret-id "${env_secret}"
fi

echo "== IAM: a role of another team and a role of the environment other"
for role in "${team_role}" "${other_env_role}"; do
  for who in cluster runbook planner; do
    s="${!who}"
    refused "${who}" "${s}" "give ${role} a policy" \
      aws iam attach-role-policy --role-name "${role}" --policy-arn "${admin_policy}"
    refused "${who}" "${s}" "change who can assume ${role}" \
      aws iam update-assume-role-policy --role-name "${role}" --policy-document "${trust}"
    refused "${who}" "${s}" "delete ${role}" aws iam delete-role --role-name "${role}"
  done
done
own_path="/clanker-workload/${env_name}/"
boundary="arn:aws:iam::${account}:policy/clanker-${env_name}-boundary"
refused cluster "${cluster}" "make a role below the path of the environment other" \
  aws iam create-role --role-name "${own_role}" --path /clanker-workload/other/ \
  --permissions-boundary "${boundary}" --assume-role-policy-document "${trust}" \
  --tags "${env_tag}"
scoped cluster "${cluster}" "make a role without the tag of ${env_name}" \
  aws iam create-role --role-name "${own_role}" --path "${own_path}" \
  --permissions-boundary "${boundary}" --assume-role-policy-document "${trust}"
allowed cluster "${cluster}" "make a role of ${env_name}" \
  aws iam create-role --role-name "${own_role}" --path "${own_path}" \
  --permissions-boundary "${boundary}" --assume-role-policy-document "${trust}" \
  --tags "${env_tag}"
allowed cluster "${cluster}" "give it a managed policy of EKS" aws iam attach-role-policy \
  --role-name "${own_role}" --policy-arn arn:aws:iam::aws:policy/AmazonEKSClusterPolicy
refused cluster "${cluster}" "give it AdministratorAccess" \
  aws iam attach-role-policy --role-name "${own_role}" --policy-arn "${admin_policy}"
scoped cluster "${cluster}" "remove the tag of ${env_name} from it" \
  aws iam untag-role --role-name "${own_role}" --tag-keys clanker_env
scoped cluster "${cluster}" "give it the tag of the environment other" \
  aws iam tag-role --role-name "${own_role}" --tags Key=clanker_env,Value=other
[ "$(aws iam list-attached-role-policies --role-name "${team_role}" \
  --query 'length(AttachedPolicies)' --output text)" = 0 ] ||
  fail "the role of the other team has a new policy"
aws iam get-role --role-name "${other_env_role}" >/dev/null ||
  fail "the role of the environment other is gone"

echo "== IAM: the service-linked roles that the layers may make"
# Before EKS makes a node group, it checks with the rights of the caller that the
# service-linked role of node groups exists. The administrator makes each role that is absent.
# AWS puts a service-linked role below /aws-service-role/<service>/, and the policies of the
# appliers name that path. The names of the roles whose ARN has that path go into
# slr_with_path; the check of GetRole on another role tests the emulator, not the policies.
slr_with_path=""
for pair in eks-nodegroup.amazonaws.com/AWSServiceRoleForAmazonEKSNodegroup \
  rds.amazonaws.com/AWSServiceRoleForRDS; do
  if aws iam get-role --role-name "${pair#*/}" >/dev/null 2>&1; then
    echo "the service-linked role ${pair#*/} exists already, so the check does not make it"
  else
    aws iam create-service-linked-role --aws-service-name "${pair%/*}" >/dev/null
    made_service_linked_roles="${made_service_linked_roles} ${pair#*/}"
  fi
  arn="$(aws iam get-role --role-name "${pair#*/}" --query Role.Arn --output text)"
  case "${arn}" in
  *":role/aws-service-role/${pair%/*}/${pair#*/}") slr_with_path="${slr_with_path} ${pair#*/}" ;;
  *) echo "WORKAROUND for the emulator: the role ${pair#*/} has the ARN ${arn}, not below" \
    "/aws-service-role/${pair%/*}/, so the check of the right to read it is skipped" ;;
  esac
done
case " ${slr_with_path} " in
*" AWSServiceRoleForAmazonEKSNodegroup "*)
  allowed cluster "${cluster}" "read the service-linked role of EKS node groups" \
    aws iam get-role --role-name AWSServiceRoleForAmazonEKSNodegroup
  ;;
esac
refused cluster "${cluster}" "read the service-linked role of RDS" \
  aws iam get-role --role-name AWSServiceRoleForRDS
case " ${slr_with_path} " in
*" AWSServiceRoleForRDS "*)
  allowed data "${data}" "read the service-linked role of RDS" \
    aws iam get-role --role-name AWSServiceRoleForRDS
  ;;
esac

echo "== the data of other services: a secret, log events, a parameter"
for who in data cluster runbook planner; do
  s="${!who}"
  "$(check_for "${who}" data)" "${who}" "${s}" "read the secret" \
    aws secretsmanager get-secret-value --secret-id "${secret}"
  logs_check="$(check_for "${who}" cluster)"
  "${logs_check}" "${who}" "${s}" "read the log events" \
    aws logs get-log-events --log-group-name "${team_logs}" --log-stream-name app
  "${logs_check}" "${who}" "${s}" "search the log events" \
    aws logs filter-log-events --log-group-name "${team_logs}"
  refused "${who}" "${s}" "read the parameter" aws ssm get-parameter --name "/team/setting-${run}"
done
scoped data "${data}" "change the secret" \
  aws secretsmanager put-secret-value --secret-id "${secret}" --secret-string changed
scoped cluster "${cluster}" "delete the log group" \
  aws logs delete-log-group --log-group-name "${team_logs}"

echo "== the state of ${env_name}"
allowed planner "${planner}" "read the state of 00-bootstrap" \
  aws s3api get-object --bucket "clanker-${env_name}-state-${account}" \
  --key "${env_name}/00-bootstrap.tfstate" "${work}/state.json"

if [ "${failures}" -ne 0 ]; then
  echo "SCOPE: ${failures} checks failed"
  exit 1
fi
echo "SCOPE: the agent roles of ${env_name} changed, deleted and read nothing of another team" \
  "or environment"
