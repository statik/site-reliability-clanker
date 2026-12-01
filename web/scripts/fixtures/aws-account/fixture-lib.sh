# shellcheck shell=bash
# shellcheck disable=SC2154 # state comes from the stand-in that sources this file.
# Helpers of the stand-ins of this directory. The caller sets "state" to the directory of
# SRC_FIXTURE_STATE.

mkdir -p "${state}"

# fail_once fails the call once when it starts with the text of SRC_FIXTURE_FAIL, so that
# a test can stop a run at one step and check that the next run goes on from there. With
# SRC_FIXTURE_DENIED it fails as AWS denies a call, with that authorization ID.
fail_once() {
  local fail="${SRC_FIXTURE_FAIL:-}" denied="${SRC_FIXTURE_DENIED:-}"
  if [ -n "${fail}" ] && [ "${1#"${fail}"}" != "$1" ] && [ ! -f "${state}/failed-once" ]; then
    touch "${state}/failed-once"
    echo "the stand-in fails once: $1" >&2
    if [ -n "${denied}" ]; then
      local link="https://us-east-1.console.aws.amazon.com/iam/home?region=us-east-1"
      echo "An error occurred (AccessDenied) when calling the ImportSnapshot operation:" \
        "User: arn:aws:sts::111122223333:assumed-role/Operator/fixture is not authorized" \
        "to perform: iam:PassRole on resource: arn:aws:iam::111122223333:role/vmimport" \
        "with an explicit deny in a service control policy. Go to" \
        "${link}#/authorization-details/${denied} for complete details, or call the" \
        "GetRequestAuthorizationDetails API with the following authorization id: ${denied}" >&2
    fi
    exit 1
  fi
}

# expire_once fails the call once, as AWS answers when the credentials of a sign-in have
# ended, when it starts with the text of SRC_FIXTURE_EXPIRE. The installer must renew the
# sign-in and run the step again.
expire_once() {
  local expire="${SRC_FIXTURE_EXPIRE:-}"
  if [ -n "${expire}" ] && [ "${1#"${expire}"}" != "$1" ] && [ ! -f "${state}/expired-once" ]; then
    touch "${state}/expired-once"
    echo "An error occurred (ExpiredToken) when calling the operation: The security token" \
      "included in the request is expired" >&2
    exit 254
  fi
}

# signed_in reports whether the environment has one sign-in: a profile and no keys, or keys
# and no profile. The keys of the wizard replace a profile, never join it.
signed_in() {
  if [ -n "${AWS_PROFILE:-}" ]; then
    [ -z "${AWS_ACCESS_KEY_ID:-}" ]
  else
    [ -n "${AWS_ACCESS_KEY_ID:-}" ] && [ -n "${AWS_SECRET_ACCESS_KEY:-}" ]
  fi
}

# count adds one to a counter of the state directory and prints it.
count() {
  local file="${state}/count-$1" value=0
  if [ -f "${file}" ]; then value="$(cat "${file}")"; fi
  value=$((value + 1))
  echo "${value}" >"${file}"
  echo "${value}"
}

# applied reports whether the home stack holds resources.
applied() {
  [ -f "${state}/home-applied" ]
}
