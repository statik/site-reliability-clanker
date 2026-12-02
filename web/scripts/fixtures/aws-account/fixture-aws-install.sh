# shellcheck shell=bash
# shellcheck disable=SC2154 # call, state, arg and refuse come from the aws stand-in.
# The answers of the aws stand-in to the calls of the installer and of the removal. The
# stand-in sources this file with "call", "state", "arg" and "refuse" set. What the calls
# make is kept in the state directory: the images that ops made, the images that docker
# pushed, the parameters, and markers that the tofu stand-in writes for the home stack.

account="111122223333"
images="${state}/images"
snapshots="${state}/snapshots"
touch "${images}" "${snapshots}" "${state}/taskdefs"

# environment prints the name of the environment of the last plan of the home stack.
environment() {
  sed -n 's/^env_name = "\(.*\)"$/\1/p' "${state}/home.tfvars"
}

not_found() {
  refuse "An error occurred ($1) when calling the $2 operation: $3"
}

# list prints a JSON list of its arguments.
list() {
  local first=true item
  printf '['
  for item in "$@"; do
    if "${first}"; then first=false; else printf ','; fi
    printf '"%s"' "${item}"
  done
  printf ']\n'
}

# lines prints a JSON list of the lines of its input.
lines() {
  awk 'BEGIN { printf "["; n = 0 } { if (n++) printf ","; printf "\"%s\"", $0 } END { print "]" }'
}

# left prints a list that is empty when the home stack holds no resource.
left() {
  if applied; then list "$1"; else list; fi
}

# The instance of the core in the group. With SRC_FIXTURE_CORE_CRASH=1, the apply of phase 2
# launches it once the watch of the installer has read the group (core-group-read), keeps it
# in core-launched until an interrupt, and its kernel faults in early boot.
core_instance="i-0f1c7e0000000001"

# core_members prints the instances of the group of the core, as the watch of phase 2 reads
# them.
core_members() {
  if [ -f "${state}/core-launched" ]; then
    echo "[{\"id\":\"${core_instance}\",\"lifecycle\":\"InService\",\"health\":\"Healthy\"}]"
  elif [ -f "${state}/phase2" ] && [ ! -f "${state}/core-stopped" ]; then
    echo "[{\"id\":\"${core_instance}\",\"lifecycle\":\"InService\",\"health\":\"Healthy\"}]"
  else
    touch "${state}/core-group-read"
    echo '[]'
  fi
}

# core_version prints the version of the launch template of the core: 1, and one more for
# each instance refresh that an apply of phase 2 with another image started (count-refresh).
core_version() {
  local refreshes=0
  if [ -f "${state}/count-refresh" ]; then refreshes="$(cat "${state}/count-refresh")"; fi
  echo $((refreshes + 1))
}

# core_versions prints the version of the launch template that the group uses, and the
# version of each instance, as the check of the health reads them.
core_versions() {
  local version
  version="$(core_version)"
  if [ ! -f "${state}/phase2" ]; then
    echo '[]'
  elif [ -f "${state}/core-stopped" ]; then
    echo "[{\"version\":\"${version}\",\"instances\":[]}]"
  else
    echo "[{\"version\":\"${version}\",\"instances\":[{\"id\":\"${core_instance}\",\"version\":\"${version}\"}]}]"
  fi
}

# core_refreshes prints the instance refreshes of the group of the core, the newest first, as
# the installer reads them. The newest is InProgress at its first read and Successful after.
core_refreshes() {
  local number reads status percent end
  if [ ! -f "${state}/count-refresh" ]; then
    echo '[]'
    return
  fi
  number="$(cat "${state}/count-refresh")"
  reads="$(count refresh-reads)"
  status=Successful percent=100 end='"2026-11-30T12:02:31Z"'
  if [ "${reads}" -le 1 ]; then
    status=InProgress percent=0 end=null
  fi
  echo "[{\"id\":\"0f1c7e00-0000-4000-8000-00000000000${number}\",\"status\":\"${status}\",
    \"reason\":\"Waiting for instances to warm up before continuing.\",\"percent\":${percent},
    \"start\":\"2026-11-30T12:00:00Z\",\"end\":${end}}]"
}

# core_targets prints the health of the targets of the core, as the watch of phase 2 reads it.
core_targets() {
  if [ -f "${state}/core-launched" ]; then
    echo "[{\"id\":\"${core_instance}\",\"state\":\"unhealthy\",\"reason\":\"Target.Timeout\",\"description\":\"Request timed out\"}]"
  elif [ -f "${state}/phase2" ]; then
    echo "[{\"id\":\"${core_instance}\",\"state\":\"healthy\",\"reason\":null,\"description\":null}]"
  else
    echo '[]'
  fi
}

# core_states prints the state of the core in EC2, as the watch of phase 2 reads it.
core_states() {
  echo "[{\"id\":\"${core_instance}\",\"state\":\"running\",\"reason\":null,\"message\":null}]"
}

# core_console prints the latest console of the core as the AWS CLI does: decoded, in a
# JSON string.
core_console() {
  if [ -f "${state}/core-launched" ]; then
    printf '%s\n' '"UEFI firmware (fixture)\r\nSynchronous Exception at 0x00000000BF7A1C24\r\n"'
  else
    printf '%s\n' '"en1: assigned 10.2.0.10\r\nThe core listens on :8080\r\n"'
  fi
}

describe_images() {
  local filters
  filters="$*"
  case "${filters}" in
  *"Name=image-id,Values="*)
    local id
    id="${filters##*Name=image-id,Values=}"
    id="${id%% *}"
    awk -v id="${id}" 'BEGIN { printf "["; n = 0 }
      $1 == id { if (n++) printf ","; printf "{\"name\":\"%s\"}", $3 }
      END { print "]" }' "${images}"
    ;;
  *"Name=tag:Name,Values="*)
    local name
    name="${filters##*Name=tag:Name,Values=}"
    name="${name%% *}"
    awk -v name="${name}" 'BEGIN{printf "["; n=0}
      $3 == name {if (n++) printf ","; printf "{\"id\":\"%s\",\"snapshot\":\"%s\"}", $1, $2}
      END{print "]"}' "${images}"
    ;;
  *"Name=name,Values="*)
    local prefix
    prefix="${filters##*Name=name,Values=}"
    prefix="${prefix%%\**}"
    awk -v prefix="${prefix}" 'index($3, prefix) == 1 { print $1 }' "${images}" | lines
    ;;
  *"Images[].ImageId"*)
    awk '$4 == "tagged" { print $1 }' "${images}" | lines
    ;;
  *"Name=tag:clanker_env"*)
    awk 'BEGIN{printf "["; n=0}
      $4 == "tagged" {if (n++) printf ","
        printf "{\"id\":\"%s\",\"snapshot_id\":\"%s\",\"name\":\"%s\"}", $1, $2, $3}
      END{print "]"}' "${images}"
    ;;
  *) refuse "the fixture has no answer for: aws ec2 describe-images ${filters}" ;;
  esac
}

ecr_images() {
  local name image dir
  name="$(arg --repository-name "$@")"
  image="$(arg --image-ids "$@")"
  dir="${state}/ecr/$(echo "${name}" | tr / _)"
  case "${image}" in
  imageTag=*)
    if [ -f "${dir}/${image#imageTag=}" ]; then
      printf '"%s"\n' "$(cat "${dir}/${image#imageTag=}")"
      return
    fi
    ;;
  imageDigest=*)
    if [ -d "${dir}" ] && grep -rqx "${image#imageDigest=}" "${dir}"; then
      printf '"%s"\n' "${image#imageDigest=}"
      return
    fi
    ;;
  esac
  not_found ImageNotFoundException DescribeImages "The image with imageId ${image} does not exist"
}

case "${call}" in
"ec2 describe-security-groups")
  case "$*" in
  *"Name=tag"*) list ;;
  *) echo '["vpc-f1c7e001"]' ;;
  esac
  ;;
"ec2 describe-network-interfaces") list ;;
"route53 list-hosted-zones")
  echo '[{"id":"/hostedzone/Z0F1C7E1","name":"example.com."},{"id":"/hostedzone/Z0F1C7E2","name":"example.com."}]'
  ;;
"route53 get-hosted-zone")
  zone="$(arg --id "$@")"
  case "${zone}:$*" in
  Z0F1C7E1:*DelegationSet*)
    # The delegated zone has the name servers that the internet knows for example.com, so
    # that the check of the delegation passes with the real resolver of the program. A test
    # that replaces the resolver gives them in SRC_FIXTURE_NAME_SERVERS.
    servers="${SRC_FIXTURE_NAME_SERVERS:-$(dig +short NS example.com)}"
    if [ -z "${servers}" ]; then
      refuse "the stand-in found no name server of example.com: it needs DNS"
    fi
    echo "${servers}" | lines
    ;;
  Z0F1C7E2:*DelegationSet*) echo '["ns-1.awsdns-01.org","ns-2.awsdns-02.net"]' ;;
  Z0F1C7E[12]:*) echo '{"name":"example.com.","private":false}' ;;
  *) not_found NoSuchHostedZone GetHostedZone "No hosted zone found with ID: ${zone}" ;;
  esac
  ;;
"ssm get-parameter") echo '"ami-0f1c7e0000000aa1"' ;;
"ec2 run-instances")
  # A launch in a subnet without a group uses the default group of the network, which the
  # owner of a shared network keeps for itself.
  if "${shared:-false}" && [ -n "$(arg --subnet-id "$@")" ] &&
    [ -z "$(arg --security-group-ids "$@")" ]; then
    refuse "An error occurred (InvalidParameterCombination) when calling the RunInstances operation: You do not have access to a default security group in VPC vpc-f1c7e001"
  fi
  case "$*" in
  *"example:owner"*)
    refuse "An error occurred (DryRunOperation) when calling the RunInstances operation: Request would have succeeded, but DryRun flag is set."
    ;;
  *)
    refuse "An error occurred (UnauthorizedOperation) when calling the RunInstances operation: You are not authorized to perform this operation. User: arn:aws:sts::${account}:assumed-role/Operator/fixture is not authorized to perform: ec2:RunInstances with an explicit deny in a service control policy. Encoded authorization failure message: ENCODED-FIXTURE-MESSAGE-$(printf '%0900d' 0)"
    ;;
  esac
  ;;
"ecr get-login-password") echo "fixture-registry-token" ;;
"ecr describe-images") ecr_images "$@" ;;
"ecr list-images")
  dir="${state}/ecr/$(arg --repository-name "$@" | tr / _)"
  if [ -d "${dir}" ]; then find "${dir}" -type f | wc -l | tr -d ' '; else echo 0; fi
  ;;
"ec2 describe-images") describe_images "$@" ;;
"ec2 create-tags")
  for resource in $(arg --resources "$@") $(echo "$*" | sed -n 's/.*--resources [^ ]* \(snap-[^ ]*\).*/\1/p'); do
    sed -i.bak "s/^\(${resource} .*\) untagged$/\1 tagged/" "${images}" "${snapshots}"
  done
  echo '{}'
  ;;
"ec2 deregister-image")
  id="$(arg --image-id "$@")"
  grep -v "^${id} " "${images}" >"${images}.new" || true
  mv "${images}.new" "${images}"
  echo '{}'
  ;;
"ec2 describe-snapshots")
  case "$*" in
  *"Name=snapshot-id,Values="*)
    id="$*"
    id="${id##*Name=snapshot-id,Values=}"
    id="${id%% *}"
    awk -v id="${id}" '$1 == id { print $1 }' "${snapshots}" | lines
    ;;
  *"Name=tag:Name,Values="*)
    prefix="$*"
    prefix="${prefix##*Name=tag:Name,Values=}"
    prefix="${prefix%%\**}"
    awk -v prefix="${prefix}" 'index($2, prefix) == 1 { print $1 }' "${snapshots}" | lines
    ;;
  *) awk '$3 == "tagged" { print $1 }' "${snapshots}" | lines ;;
  esac
  ;;
"ec2 delete-snapshot")
  id="$(arg --snapshot-id "$@")"
  grep -v "^${id} " "${snapshots}" >"${snapshots}.new" || true
  mv "${snapshots}.new" "${snapshots}"
  echo '{}'
  ;;
"elbv2 describe-target-health")
  case "$*" in
  *Target.Id*) core_targets ;;
  *) if [ -f "${state}/phase2" ]; then echo '["healthy"]'; else echo '[]'; fi ;;
  esac
  ;;
"ec2 get-console-output") core_console ;;
"ec2 describe-instances") core_states ;;
"ssm put-parameter")
  mkdir -p "${state}/parameters"
  value="$(arg --value "$@")"
  cp "${value#file://}" "${state}/parameters/$(arg --name "$@" | tr / _)"
  echo '{"Version":1}'
  ;;
"s3api head-object")
  if [ -f "${state}/s3/$(arg --key "$@" | tr / _)" ]; then echo '{}'; else
    not_found 404 HeadObject "Not Found"
  fi
  ;;
"s3api head-bucket")
  if [ -f "${state}/buckets" ]; then echo '{}'; else not_found 404 HeadBucket "Not Found"; fi
  ;;
"autoscaling describe-auto-scaling-groups")
  case "$*" in
  *"length(Instances)"*)
    if [ ! -f "${state}/phase2" ]; then echo '[]'; elif [ -f "${state}/core-stopped" ]; then
      echo '[0]'
    else echo '[1]'; fi
    ;;
  *LaunchTemplate.Version*) core_versions ;;
  *) core_members ;;
  esac
  ;;
"autoscaling describe-instance-refreshes") core_refreshes ;;
"autoscaling update-auto-scaling-group")
  touch "${state}/core-stopped"
  echo '{}'
  ;;
"ecs describe-clusters")
  if applied; then list "arn:aws:ecs:us-west-2:${account}:cluster/$(arg --clusters "$@")"; else list; fi
  ;;
"ecs list-tasks")
  if applied && [ ! -f "${state}/tasks-stopped" ]; then
    list "arn:aws:ecs:us-west-2:${account}:task/$(arg --cluster "$@")/0f1c7e"
  else list; fi
  ;;
"ecs stop-task")
  touch "${state}/tasks-stopped"
  echo '{}'
  ;;
"ecs describe-tasks") list ;;
"ecs list-task-definitions")
  prefix="$(arg --family-prefix "$@")"
  status="$(arg --status "$@")"
  awk -v prefix="${prefix}" -v status="${status:-ACTIVE}" \
    'index($1, "task-definition/" prefix) > 0 && $2 == status { print $1 }' \
    "${state}/taskdefs" | lines
  ;;
"ecs delete-task-definitions")
  for arn in $(echo "$*" | sed 's/.*--task-definitions //; s/ --.*//'); do
    grep -v "^${arn} " "${state}/taskdefs" >"${state}/taskdefs.new" || true
    mv "${state}/taskdefs.new" "${state}/taskdefs"
  done
  echo '{}'
  ;;
"iam list-roles")
  case "$*" in
  *--path-prefix*) if applied; then echo '[["clanker-fixture-core","clanker-fixture-core"]]'; else list; fi ;;
  *) left "clanker-fixture-core" ;;
  esac
  ;;
"iam list-policies")
  case "$*" in
  *--path-prefix*) list ;;
  *) left "clanker-fixture-boundary" ;;
  esac
  ;;
"iam list-role-tags") printf '"%s"\n' "$(environment)" ;;
"s3api get-bucket-tagging")
  if [ -f "${state}/buckets" ]; then printf '"%s"\n' "$(environment)"; else
    not_found NoSuchBucket GetBucketTagging "The specified bucket does not exist"
  fi
  ;;
"iam list-instance-profiles") left "clanker-fixture-core" ;;
"logs describe-log-groups") left "/clanker/fixture/runner" ;;
"ssm get-parameters-by-path") left "/src/fixture/CLANKER_DATABASE_URL" ;;
"ecr describe-repositories") left "clanker-fixture/runner" ;;
"kms list-aliases") left "alias/clanker-fixture-settings" ;;
"route53 list-resource-record-sets") left "src-fixture.example.com." ;;
"resourcegroupstaggingapi get-resources") left "arn:aws:rds:us-west-2:${account}:db:clanker" ;;
*)
  echo "the fixture has no answer for: aws $*" >&2
  exit 1
  ;;
esac
