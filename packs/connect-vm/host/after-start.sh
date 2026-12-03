#!/usr/bin/env bash
# The hook after_start of the pack connect-vm (docs/PACKS.md E.6). The host runs it as root
# after each start of Connect in a step of the core, with FIRST_START=1 the first time. The
# step prints the status of the licence itself.
#
# It makes the first user of Connect, the administrator admin, with the password that the
# core made. Only the step licence gives that password (CLANKER_INPUT_ADMIN_PASSWORD), after
# it put a licence in place: without a valid licence Connect answers 402. While Connect has
# no user, POST /__api__/v1/users makes the first user without an API key for anyone who
# reaches it, so the hook asks Connect on the loopback address before the port of the host
# is open to the network. It changes nothing when a first user exists.
set -euo pipefail

readonly connect=http://127.0.0.1:3939
readonly settings=$connect/__api__/v1/server_settings/public
readonly users=$connect/__api__/v1/users

# first_user prints yes while Connect has no user, no when it has one, and 402 without a
# valid licence. self_registration of the public settings is true only while no user
# exists, because the configuration turns self-registration off.
first_user() {
  local answer status tries=0
  while :; do
    answer=$(curl -s -w ' %{http_code}' "$settings" || true)
    status=${answer##* }
    case $status in
    200) break ;;
    402)
      echo 402
      return 0
      ;;
    esac
    tries=$((tries + 1))
    if ((tries >= 60)); then
      echo "Connect did not answer $settings: status $status" >&2
      return 1
    fi
    sleep 5
  done
  case $(printf '%s' "${answer% *}" | tr -d ' \n') in
  *'"self_registration":true'*) echo yes ;;
  *'"self_registration":false'*) echo no ;;
  *)
    echo "the public settings of Connect have no self_registration" >&2
    return 1
    ;;
  esac
}

if [[ -z ${CLANKER_INPUT_ADMIN_PASSWORD:-} ]]; then
  echo "The first administrator of Connect waits for the step licence"
  exit 0
fi

state=$(first_user)
case $state in
402)
  echo "Connect answers 402: it has no valid licence, so the first administrator waits"
  exit 0
  ;;
no)
  echo "Connect has a first user"
  exit 0
  ;;
esac

# The password goes to curl on its standard input, not on its command line. It is base64
# for URLs, so it needs no escape in JSON.
readonly user='"username":"admin","email":"admin@example.com","first_name":"Connect"'
answer=$(printf '{%s,"last_name":"Administrator","password":"%s"}' "$user" \
  "$CLANKER_INPUT_ADMIN_PASSWORD" |
  curl -s -w ' %{http_code}' -X POST -H 'Content-Type: application/json' \
    --data-binary @- "$users")
status=${answer##* }

state=$(first_user)
if [[ $state != no ]]; then
  echo "POST $users answered $status and Connect has no user" >&2
  exit 1
fi
case $status in
200 | 201) echo "Made the first administrator admin" ;;
*) echo "Connect has a first user (POST $users answered $status)" ;;
esac
