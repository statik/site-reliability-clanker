#!/bin/sh
# The first user of Coder, the owner, ends with the password that the core makes
# (packs/coder/PACK.md). The Job first-user of the extras chart runs this script after each
# install and upgrade, with:
#
#   CODER_URL         the Service of the Coder chart
#   FIRST_USER_EMAIL  the email address and the user name of the first user
#   FIRST_USER_NAME
#   FIRST_PASSWORD    the random value of coder-generated, the first password
#   ADMIN_PASSWORD    the generated input of coder-inputs, the password of the core
#
# 1. While Coder has no user, it makes the first user with FIRST_PASSWORD.
# 2. When ADMIN_PASSWORD signs in, it changes nothing.
# 3. When FIRST_PASSWORD signs in, it changes the password to ADMIN_PASSWORD. Coder then ends
#    every session and token of that user.
# 4. When neither signs in, a person set the password, and it changes nothing. The dashboard
#    then shows no password (docs/PACKS.md D.1).
#
# Each password is letters, digits, - and _, so it needs no escape in JSON. A password goes
# to curl on its standard input and a session token in a variable of curl, never on a
# command line.
set -eu

first="${CODER_URL}/api/v2/users/first"
login="${CODER_URL}/api/v2/users/login"

# fail prints the message and stops the Job, which Kubernetes then starts again.
fail() {
  echo "$*" >&2
  exit 1
}

# first_status prints 200 when Coder has a first user and 404 when it has none. It waits
# while coderd does not answer.
first_status() {
  tries=0
  while :; do
    status="$(curl -s -o /dev/null -w '%{http_code}' "${first}" || true)"
    case "${status}" in
    200 | 404)
      echo "${status}"
      return 0
      ;;
    esac
    tries=$((tries + 1))
    if [ "${tries}" -ge 60 ]; then
      fail "coderd did not answer ${first}: status ${status}"
    fi
    sleep 5
  done
}

# make_first_user makes the first user with FIRST_PASSWORD.
make_first_user() {
  answer="$({
    printf '{"email":"%s","username":"%s",' "${FIRST_USER_EMAIL}" "${FIRST_USER_NAME}"
    printf '"name":"Coder admin","password":"%s","trial":false}' "${FIRST_PASSWORD}"
  } | curl -sS -w ' %{http_code}' -X POST -H 'Content-Type: application/json' \
    --data-binary @- "${first}")"
  status="${answer##* }"
  case "${status}" in
  201) echo "made the first user ${FIRST_USER_NAME}" ;;
  409) echo "the first user exists" ;;
  *) fail "POST ${first} answered ${status}: ${answer% *}" ;;
  esac
}

# session signs in as the first user with the password $1 and prints the session token. It
# prints nothing when Coder refuses the password; another answer stops the Job.
session() {
  answer="$(printf '{"email":"%s","password":"%s"}' "${FIRST_USER_EMAIL}" "$1" |
    curl -sS -w ' %{http_code}' -X POST -H 'Content-Type: application/json' \
      --data-binary @- "${login}")"
  status="${answer##* }"
  case "${status}" in
  201)
    printf '%s' "${answer% *}" | sed -n 's/.*"session_token":"\([^"]*\)".*/\1/p'
    ;;
  400 | 401 | 403) ;;
  *) fail "POST ${login} answered ${status}" ;;
  esac
}

# change_password changes the password of the first user from FIRST_PASSWORD to
# ADMIN_PASSWORD, in the session $1.
change_password() {
  CODER_SESSION_TOKEN="$1"
  export CODER_SESSION_TOKEN
  answer="$(printf '{"old_password":"%s","password":"%s"}' "${FIRST_PASSWORD}" \
    "${ADMIN_PASSWORD}" |
    curl -sS -w ' %{http_code}' -X PUT -H 'Content-Type: application/json' \
      --variable %CODER_SESSION_TOKEN \
      --expand-header 'Coder-Session-Token: {{CODER_SESSION_TOKEN}}' \
      --data-binary @- "${CODER_URL}/api/v2/users/me/password")"
  status="${answer##* }"
  if [ "${status}" != 204 ]; then
    fail "PUT /api/v2/users/me/password answered ${status}: ${answer% *}"
  fi
}

if [ "$(first_status)" = 404 ]; then
  make_first_user
fi

# An assignment stops the script when session fails (set -e).
token="$(session "${ADMIN_PASSWORD}")"
if [ -n "${token}" ]; then
  echo "${FIRST_USER_NAME} has the password of the core"
  exit 0
fi
token="$(session "${FIRST_PASSWORD}")"
if [ -z "${token}" ]; then
  echo "neither the password of the core nor the first password signs in as" \
    "${FIRST_USER_NAME}: a person set its password, and the Job leaves it"
  exit 0
fi
change_password "${token}"
token="$(session "${ADMIN_PASSWORD}")"
if [ -z "${token}" ]; then
  fail "the password of the core does not sign in as ${FIRST_USER_NAME} after the change"
fi
echo "${FIRST_USER_NAME} has the password of the core in place of the first password"
