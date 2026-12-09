#!/usr/bin/env bash
# Propose changes with plain git on a core of the local target that has the sign-in on, and
# check the path from the push to the approval (docs/GIT.md):
#   - carol makes a token in the dashboard and clones the platform repository with it;
#   - a push to main, a clone with no token and, at the end, a fetch with the revoked token
#     are refused;
#   - a push of a branch propose/... that changes a value of the application opens a work
#     item that plans and waits; the email asks for an approval that names carol;
#   - alice approves it, and it applies, verifies and merges into main;
#   - carol cannot approve her own change of 10-network (tier T3), and rejects it.
#
# Usage: scripts/verify/push_check.sh <base URL of the core> <URL of the fake identity
#        provider> <URL of the API of mailpit> <directory of the environment's stacks>
# For example: push_check.sh http://127.0.0.1:7270 http://127.0.0.1:7290 \
#   http://127.0.0.1:8125 local
#
# The core runs with CLANKER_OIDC_ISSUER set to the fake identity provider, its first
# deployment is Done, and carol (admin), alice and bob (approvers) can sign in. The check
# uses its own git configuration and home directory, and leaves the branches it pushed.
set -euo pipefail

base="$1"
idp="$2"
mail="$3"
cloud="${4:-local}"
work="$(mktemp -d)"
failures=0
app_vars="platform/stacks/${cloud}/50-app/terraform.tfvars"
network_vars="platform/stacks/${cloud}/10-network/terraform.tfvars"
stamp="$(date +%s)"

fail() {
  echo "FAILED: $1"
  failures=$((failures + 1))
}

pass() {
  echo "ok: $1"
}

# json reads a field of JSON on standard input with a Python expression on the value d.
json() {
  python3 -c "import json, sys; d = json.load(sys.stdin); print($1)"
}

# sign_in signs a cookie jar of the person $1 in.
sign_in() {
  curl -fs -X POST "${idp}/person?email=$1@example.com&verified=true"
  curl -fs -o /dev/null -L -c "${work}/$1.jar" -b "${work}/$1.jar" "${base}/auth/login"
}

# api calls the API as the person $1: api <person> <method> <path> [body].
api() {
  curl -s -b "${work}/$1.jar" -X "$2" -H 'Content-Type: application/json' \
    ${4:+-d "$4"} "${base}/api/v1$3"
}

# status prints the HTTP status of a call of the API as the person $1.
status() {
  curl -s -o /dev/null -w '%{http_code}' -b "${work}/$1.jar" -X "$2" \
    -H 'Content-Type: application/json' ${4:+-d "$4"} "${base}/api/v1$3"
}

# git_as runs git with no configuration of this machine. The file $1 holds the token that
# the credential helper gives as the password; an empty file gives none.
git_as() {
  local token_file="$1"
  shift
  local helper="!f() { test \"\$1\" = get && test -s '${token_file}' && printf 'username=x\\npassword=%s\\n' \"\$(cat '${token_file}')\"; }; f"
  HOME="${work}/home" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null \
    GIT_TERMINAL_PROMPT=0 GIT_AUTHOR_NAME="Carol Reyes" GIT_AUTHOR_EMAIL=carol@example.com \
    GIT_COMMITTER_NAME="Carol Reyes" GIT_COMMITTER_EMAIL=carol@example.com \
    git -c credential.helper= -c "credential.helper=${helper}" "$@"
}

# wait_state waits up to $3 seconds until the work item $1 is in one of the states $2
# (separated by |), and prints its state.
wait_state() {
  local state=""
  for _ in $(seq 1 "$3"); do
    state="$(api carol GET "/work-items/$1" | json 'd["work_item"]["state"]')"
    if [[ "|$2|" == *"|${state}|"* ]]; then
      break
    fi
    sleep 1
  done
  echo "${state}"
}

# make_token makes a token of scope api of carol in the browser session and writes it to the
# file $1. It prints the ID of the token.
make_token() {
  local body answer
  body="{\"name\":\"push check ${stamp}\",\"scope\":\"api\",\"days\":1}"
  answer="$(api carol POST /tokens "${body}")"
  echo "${answer}" | json 'd["secret"]' >"$1"
  echo "${answer}" | json 'd["token"]["id"]'
}

# mail_names waits up to 30 seconds for an email in mailpit about the work item $1 whose
# text holds $2.
mail_names() {
  python3 -c '
import json, sys, time, urllib.request
mail, item, text = sys.argv[1:4]
def get(path):
    with urllib.request.urlopen(mail + path, timeout=10) as answer:
        return json.load(answer)
for _ in range(30):
    for message in get("/api/v1/search?query=" + item)["messages"]:
        if text in get("/api/v1/message/" + message["ID"])["Text"]:
            sys.exit(0)
    time.sleep(1)
sys.exit(1)
' "${mail}" "$1" "$2"
}

# work_item_of prints the work item that the output of a push names.
work_item_of() {
  grep -o 'Proposed as work item WI-[0-9]*' <<<"$1" | grep -o 'WI-[0-9]*' || true
}

for person in carol alice bob; do sign_in "${person}"; done
mkdir -p "${work}/home"
: >"${work}/none.token"

echo "== a token from the dashboard clones the platform repository"
token_id="$(make_token "${work}/carol.token")"
git_as "${work}/carol.token" clone -q "${base}/git/platform-live.git" "${work}/clone"
pass "carol cloned with token ${token_id}"
if git_as "${work}/none.token" clone -q "${base}/git/platform-live.git" "${work}/nobody" 2>"${work}/nobody.log"; then
  fail "a clone with no token worked"
else
  pass "a clone with no token is refused: $(tail -n 1 "${work}/nobody.log")"
fi

echo "== a push to main is refused with how to propose"
cd "${work}/clone"
git_as "${work}/carol.token" switch -q -c "propose/replicas-${stamp}"
current="$(grep -o 'api_replicas *= *[0-9]*' "${app_vars}" | grep -o '[0-9]*$')"
replicas=$((current == 1 ? 2 : 1))
sed -i.bak "s/^api_replicas\( *\)= *[0-9]*/api_replicas\1= ${replicas}/" "${app_vars}"
rm -f "${app_vars}.bak"
git_as "${work}/carol.token" commit -q -am "Run ${replicas} api replicas"
if git_as "${work}/carol.token" push origin HEAD:main >"${work}/main.log" 2>&1; then
  fail "a push to main worked"
elif grep -q 'remote rejected.*propose/<name>' "${work}/main.log"; then
  pass "the push to main is refused: $(grep 'remote rejected' "${work}/main.log")"
else
  fail "the refusal of main does not say how to propose: $(cat "${work}/main.log")"
fi

echo "== a push of propose/replicas-${stamp} opens a work item that waits"
git_as "${work}/carol.token" push origin "propose/replicas-${stamp}" >"${work}/push.log" 2>&1
cat "${work}/push.log"
item="$(work_item_of "$(cat "${work}/push.log")")"
if [ -z "${item}" ]; then
  fail "the push names no work item"
  exit 1
fi
state="$(wait_state "${item}" "AwaitingApproval|Failed|ChangesRequested" 600)"
detail="$(api carol GET "/work-items/${item}")"
tier="$(echo "${detail}" | json 'd["work_item"]["tier"]')"
author="$(echo "${detail}" | json 'd.get("author", {}).get("name", "")')"
if [ "${state}" = AwaitingApproval ] && [ "${tier}" = T2 ] && [ "${author}" = carol ]; then
  pass "${item} waits for approval at tier ${tier}, by ${author}"
else
  fail "${item} is ${state} at tier ${tier} by '${author}'"
fi
if echo "${detail}" | json 'd.get("diff", "")' | grep -q "api_replicas.*${replicas}"; then
  pass "the detail of ${item} has the diff"
else
  fail "the detail of ${item} has no diff of the change"
fi
if mail_names "${item}" "Proposed by: Carol Reyes"; then
  pass "the email that asks for the approval of ${item} names Carol Reyes"
else
  fail "no email names the author of ${item}"
fi

echo "== alice approves ${item}; it applies, verifies and merges"
if [ "$(status alice POST "/work-items/${item}/decision" '{"decision":"approve","comment":"push check"}')" = 200 ]; then
  pass "alice approved ${item}"
else
  fail "the approval of alice was refused"
fi
state="$(wait_state "${item}" "Done|Failed|RolledBack" 900)"
if [ "${state}" = Done ]; then
  pass "${item} is Done after its apply and verification"
else
  fail "${item} ended ${state}"
fi
git_as "${work}/carol.token" fetch -q origin
if git_as "${work}/carol.token" show "origin/main:${app_vars}" | grep -q "api_replicas *= *${replicas}"; then
  pass "main has the change"
else
  fail "main does not have the change"
fi

echo "== carol cannot approve her own change of 10-network (tier T3)"
git_as "${work}/carol.token" switch -q -c "propose/network-${stamp}" origin/main
sed -i.bak 's|^network_cidr = "172\.\([0-9]*\)\.0\.0/16"|network_cidr = "172.31.0.0/16"|' "${network_vars}"
rm -f "${network_vars}.bak"
git_as "${work}/carol.token" commit -q -am "Move the network"
git_as "${work}/carol.token" push origin "propose/network-${stamp}" >"${work}/network.log" 2>&1
network="$(work_item_of "$(cat "${work}/network.log")")"
state="$(wait_state "${network}" "AwaitingApproval|Failed|ChangesRequested" 600)"
tier="$(api carol GET "/work-items/${network}" | json 'd["work_item"]["tier"]')"
answer="$(api carol POST "/work-items/${network}/decision" '{"decision":"approve","comment":"my own"}')"
if [ "${state}" = AwaitingApproval ] && [ "${tier}" = T3 ] && [[ "${answer}" == *"carol proposed ${network}"* ]]; then
  pass "carol's approval of her own T3 change ${network} is refused"
else
  fail "${network} is ${state} at ${tier}; the answer to carol's approval: ${answer}"
fi
api carol POST "/work-items/${network}/decision" \
  '{"decision":"reject","comment":"the push check ends here"}' >/dev/null
if [ "$(wait_state "${network}" "Rejected" 30)" = Rejected ]; then
  pass "carol rejected her own change ${network}"
else
  fail "carol could not reject ${network}"
fi

echo "== a revoked token is refused"
api carol DELETE "/tokens/${token_id}" >/dev/null
if git_as "${work}/carol.token" fetch -q origin 2>"${work}/revoked.log"; then
  fail "a fetch with the revoked token worked"
else
  pass "a fetch with the revoked token is refused: $(tail -n 1 "${work}/revoked.log")"
fi
events="$(api carol GET "/events?types=git.pushed,git.push_refused&limit=20" | json '"; ".join(e["type"] + " by " + e["actor"] for e in d)')"
echo "audit: ${events}"

cd /
if [ "${failures}" -eq 0 ]; then
  echo "RESULT: every check of the push passed"
  exit 0
fi
echo "RESULT: ${failures} checks failed; see ${work}"
exit 1
