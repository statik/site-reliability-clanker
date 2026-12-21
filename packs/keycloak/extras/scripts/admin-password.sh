#!/bin/sh
# The temporary administrator of the realm master ends with the password that the core
# makes (packs/keycloak/PACK.md). The Job admin-password of the extras chart runs this
# script after each install and upgrade, with:
#
#   KEYCLOAK_URL    the Service of the Keycloak chart
#   ADMIN_USER      the temporary administrator that Keycloak made at its first start
#   FIRST_PASSWORD  the random value of keycloak-generated, the password of that start
#   ADMIN_PASSWORD  the generated input of keycloak-inputs, the password of the core
#
# 1. When ADMIN_PASSWORD signs in, it changes nothing.
# 2. When FIRST_PASSWORD signs in, it sets the password of ADMIN_USER to ADMIN_PASSWORD
#    through the admin API.
# 3. When neither signs in, a person set the password or removed the user, and it changes
#    nothing. The dashboard then shows no password (docs/PACKS.md D.1).
#
# Each password is letters, digits, - and _, so it needs no escape in a form or in JSON. A
# password goes to curl on its standard input and a token in a variable of curl, never on a
# command line.
set -eu

master="${KEYCLOAK_URL}/realms/master"
admin="${KEYCLOAK_URL}/admin/realms/master"

# fail prints the message and stops the Job, which Kubernetes then starts again.
fail() {
  echo "$*" >&2
  exit 1
}

# access_token signs in as ADMIN_USER with the password $1 through the client admin-cli of
# the realm master and prints the access token. It prints nothing when Keycloak refuses the
# password, and waits while Keycloak does not answer.
access_token() {
  tries=0
  while :; do
    answer="$(printf 'grant_type=password&client_id=admin-cli&username=%s&password=%s' \
      "${ADMIN_USER}" "$1" |
      curl -s -w ' %{http_code}' -X POST \
        -H 'Content-Type: application/x-www-form-urlencoded' \
        --data-binary @- "${master}/protocol/openid-connect/token" || true)"
    status="${answer##* }"
    case "${status}" in
    200)
      printf '%s' "${answer% *}" | sed -n 's/.*"access_token":"\([^"]*\)".*/\1/p'
      return 0
      ;;
    400 | 401 | 403) return 0 ;;
    esac
    tries=$((tries + 1))
    if [ "${tries}" -ge 60 ]; then
      fail "Keycloak did not answer the token endpoint of the realm master: status ${status}"
    fi
    sleep 5
  done
}

# user_id prints the ID of ADMIN_USER, with the access token in KEYCLOAK_TOKEN.
user_id() {
  answer="$(curl -sS -w ' %{http_code}' --variable %KEYCLOAK_TOKEN \
    --expand-header 'Authorization: Bearer {{KEYCLOAK_TOKEN}}' \
    "${admin}/users?username=${ADMIN_USER}&exact=true&briefRepresentation=true")"
  status="${answer##* }"
  if [ "${status}" != 200 ]; then
    fail "GET the user ${ADMIN_USER} of the realm master answered ${status}"
  fi
  id="$(printf '%s' "${answer% *}" | grep -o '"id":"[0-9a-f-]*"' | head -n 1 | cut -d '"' -f 4)"
  if [ -z "${id}" ]; then
    fail "the realm master has no user ${ADMIN_USER}"
  fi
  echo "${id}"
}

# reset_password sets the password of the user $1 to ADMIN_PASSWORD, with the access token
# in KEYCLOAK_TOKEN.
reset_password() {
  answer="$(printf '{"type":"password","value":"%s","temporary":false}' "${ADMIN_PASSWORD}" |
    curl -sS -w ' %{http_code}' -X PUT -H 'Content-Type: application/json' \
      --variable %KEYCLOAK_TOKEN \
      --expand-header 'Authorization: Bearer {{KEYCLOAK_TOKEN}}' \
      --data-binary @- "${admin}/users/$1/reset-password")"
  status="${answer##* }"
  if [ "${status}" != 204 ]; then
    fail "PUT the password of ${ADMIN_USER} answered ${status}: ${answer% *}"
  fi
}

# An assignment stops the script when access_token fails (set -e).
token="$(access_token "${ADMIN_PASSWORD}")"
if [ -n "${token}" ]; then
  echo "${ADMIN_USER} has the password of the core"
  exit 0
fi
KEYCLOAK_TOKEN="$(access_token "${FIRST_PASSWORD}")"
if [ -z "${KEYCLOAK_TOKEN}" ]; then
  echo "neither the password of the core nor the first password signs in as" \
    "${ADMIN_USER}: a person set its password or removed the user, and the Job leaves it"
  exit 0
fi
export KEYCLOAK_TOKEN
id="$(user_id)"
reset_password "${id}"
token="$(access_token "${ADMIN_PASSWORD}")"
if [ -z "${token}" ]; then
  fail "the password of the core does not sign in as ${ADMIN_USER} after the change"
fi
echo "${ADMIN_USER} has the password of the core in place of the first password"
