# shellcheck shell=bash
# shellcheck disable=SC2154 # call, state, arg and refuse come from the aws stand-in.
# The answers of the aws stand-in to the calls of the machine image of the core, which do
# not use the AWS SDK yet. The stand-in sources this file with "call", "state", "arg" and
# "refuse" set. The images and the snapshots that ops made are kept in the state directory.

images="${state}/images"
snapshots="${state}/snapshots"
touch "${images}" "${snapshots}"

# lines prints a JSON list of the lines of its input.
lines() {
  awk 'BEGIN { printf "["; n = 0 } { if (n++) printf ","; printf "\"%s\"", $0 } END { print "]" }'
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
  *"Name=tag:clanker_env"*)
    awk 'BEGIN{printf "["; n=0}
      $4 == "tagged" {if (n++) printf ","
        printf "{\"id\":\"%s\",\"snapshot_id\":\"%s\",\"name\":\"%s\"}", $1, $2, $3}
      END{print "]"}' "${images}"
    ;;
  *) refuse "the fixture has no answer for: aws ec2 describe-images ${filters}" ;;
  esac
}

case "${call}" in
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
  id="$*"
  id="${id##*Name=snapshot-id,Values=}"
  id="${id%% *}"
  awk -v id="${id}" '$1 == id { print $1 }' "${snapshots}" | lines
  ;;
"ec2 delete-snapshot")
  id="$(arg --snapshot-id "$@")"
  grep -v "^${id} " "${snapshots}" >"${snapshots}.new" || true
  mv "${snapshots}.new" "${snapshots}"
  echo '{}'
  ;;
*)
  echo "the fixture has no answer for: aws $*" >&2
  exit 1
  ;;
esac
