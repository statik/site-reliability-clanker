#!/usr/bin/env bash
# Restore the newest backup of the runbook data-backup: its database dump and its archive of
# the data directory, both from the same time, while the server is stopped. Start the server
# again, also when a step fails. The definition restore.json declares the outputs that this
# script writes to OUTPUT_FILE.
set -euo pipefail

data="${TARGET_DATA:?is empty: on a cloud the platform has no backup volume for the data directory}"
namespace="${TARGET_APPLICATION:?is empty: the control plane sets the namespace of the application}"
helper="connect-data-0"

# The archive goes from the backup volume to the data pod through a file of this job that
# only its user can read. kubectl exec loses the standard input that another kubectl exec
# writes into a pipe.
umask 077
work="$(mktemp -d)"
stopped=false
swapping=false

backups() {
  kubectl -n "${data}" exec postgres-0 -- "$@"
}

in_helper() {
  kubectl -n "${namespace}" exec -i "${helper}" -- sh -c "set -eu; $1"
}

# pods lists the pods of the server deployment, by the selector of the deployment.
pods() {
  local selector
  # shellcheck disable=SC2016 # a template of kubectl, which the shell must not expand
  selector="$(kubectl -n "${namespace}" get deployment connect \
    -o go-template='{{range $k, $v := .spec.selector.matchLabels}}{{$k}}={{$v}},{{end}}')"
  kubectl -n "${namespace}" get pods -l "${selector%,}" -o name
}

start_server() {
  kubectl -n "${namespace}" patch deployment connect --type merge -p '{"spec":{"replicas":1}}'
  kubectl -n "${namespace}" rollout status deployment/connect --timeout=600s
  stopped=false
}

stop_server() {
  stopped=true
  kubectl -n "${namespace}" patch deployment connect --type merge -p '{"spec":{"replicas":0}}'
  for _ in $(seq 1 60); do
    if [[ -z "$(pods)" ]]; then
      echo "the server is stopped"
      return 0
    fi
    sleep 5
  done
  echo "the server did not stop in 300 seconds" >&2
  return 1
}

# A failure before the swap leaves the data directory as it was. A failure during the swap
# leaves /data/.restore-new and /data/.restore-old for a person.
finish() {
  rm -f "${work}/data.tar.gz"
  rmdir "${work}"
  if [[ "${swapping}" == "false" ]]; then
    in_helper 'rm -rf /data/.restore-new /scratch/restore.tar.gz' </dev/null || true
  fi
  if [[ "${stopped}" == "true" ]]; then
    start_server
  fi
}
trap finish EXIT

archive="$(backups sh -c 'ls -1 /backups/connect-data-*.tar.gz 2>/dev/null | sort | tail -1')"
if [[ -z "${archive}" ]]; then
  echo "no backup of the data directory in /backups: run the runbook data-backup first" >&2
  exit 1
fi
stamp="${archive#/backups/connect-data-}"
stamp="${stamp%.tar.gz}"
dump="/backups/connect-${stamp}.dump"
if ! backups test -s "${dump}"; then
  echo "the backup ${archive} has no database dump ${dump} of the same time" >&2
  exit 1
fi
backups sh -c "cd /backups && sha256sum -c '$(basename "${archive}").sha256'"
stored_sum="$(backups cut -d ' ' -f 1 "${archive}.sha256")"
echo "restoring ${dump} and ${archive}"

# 1. Copy the archive into the data pod and check it. The archive holds the licence file and
# the key of the encrypted settings, so no step prints its file names.
backups cat "${archive}" >"${work}/data.tar.gz"
in_helper 'cat > /scratch/restore.tar.gz' <"${work}/data.tar.gz"
rm -f "${work}/data.tar.gz"
copied_sum="$(in_helper 'sha256sum /scratch/restore.tar.gz' </dev/null | cut -d ' ' -f 1)"
if [[ "${copied_sum}" != "${stored_sum}" ]]; then
  echo "the copy of ${archive} in the data pod is not the archive of the backup" >&2
  exit 1
fi

stop_server

# 2. Unpack the archive beside the data directory. A broken archive fails here, before
# anything changes.
in_helper 'rm -rf /data/.restore-new && mkdir /data/.restore-new &&
  tar -xzf /scratch/restore.tar.gz -C /data/.restore-new --numeric-owner &&
  rm -f /scratch/restore.tar.gz' </dev/null
echo "unpacked ${archive}"

# 3. Restore the database in one transaction: drop what the role of the pack owns, then
# make the objects of the dump as that role. A failure changes nothing.
backups sh -c "pg_restore --no-owner --role=connect --file=- '${dump}' |
  psql -U postgres -d connect -q -o /dev/null -v ON_ERROR_STOP=1 --single-transaction \
    -c 'DROP OWNED BY connect' -f -"
tables="$(backups psql -U postgres -d connect -At -c \
  "SELECT count(*) FROM pg_tables WHERE tableowner = 'connect'")"
echo "database restored from ${dump}: ${tables} tables"

# 4. Put the unpacked files in place of the data directory.
swapping=true
in_helper 'rm -rf /data/.restore-old && mkdir /data/.restore-old &&
  find /data -mindepth 1 -maxdepth 1 ! -name .restore-new ! -name .restore-old \
    -exec mv {} /data/.restore-old/ \; &&
  find /data/.restore-new -mindepth 1 -maxdepth 1 -exec mv {} /data/ \; &&
  rm -rf /data/.restore-new /data/.restore-old' </dev/null
swapping=false
echo "data directory restored from ${archive}"

start_server

{
  echo "backup_file=${archive}"
  echo "database_file=${dump}"
  echo "tables=${tables}"
} >>"${OUTPUT_FILE}"
