#!/usr/bin/env bash
# Back up the data directory and the database of Connect together, while the server is
# stopped, as Posit asks: a restore needs both from the same time. Start the server again,
# also when a step fails. Apply the retention policy. The definition data-backup.json
# declares the outputs that this script writes to OUTPUT_FILE.
set -euo pipefail

data="${TARGET_DATA:?is empty: on a cloud the platform has no backup volume for the data directory}"
namespace="${TARGET_APPLICATION:?is empty: the control plane sets the namespace of the application}"
helper="connect-data-0"

stamp="$(date -u +%Y%m%dT%H%M%SZ)"
dump="/backups/connect-${stamp}.dump"
archive="/backups/connect-data-${stamp}.tar.gz"

# The archive goes from the data pod to the backup volume through a file of this job that
# only its user can read. kubectl exec loses the standard input that another kubectl exec
# writes into a pipe: the copy then has 0 bytes.
umask 077
work="$(mktemp -d)"
stopped=false
written=false

backups() {
  kubectl -n "${data}" exec postgres-0 -- "$@"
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

# A run that fails leaves no part of its backup, so the newest backup stays a whole one.
finish() {
  rm -f "${work}/data.tar.gz"
  rmdir "${work}"
  if [[ "${written}" == "false" ]]; then
    backups rm -f "${dump}" "${archive}" "${archive}.sha256" || true
  fi
  if [[ "${stopped}" == "true" ]]; then
    start_server
  fi
}
trap finish EXIT

stop_server

backups pg_dump -U postgres -d connect --format=custom --file="${dump}"
objects="$(backups sh -c "pg_restore --list '${dump}' | wc -l" | tr -d '[:space:]')"
echo "database backup written: ${dump}, ${objects} objects"
if [[ "${objects}" -lt 5 ]]; then
  echo "the database backup lists fewer than 5 objects" >&2
  exit 1
fi

# The archive holds the licence file and the key of the encrypted settings, so no step
# prints its file names.
in_helper() {
  kubectl -n "${namespace}" exec "${helper}" -- sh -c "set -eu; $1"
}
made_sum="$(in_helper 'rm -f /scratch/backup.tar.gz &&
  tar -C /data --numeric-owner -czf /scratch/backup.tar.gz . &&
  sha256sum /scratch/backup.tar.gz' | cut -d ' ' -f 1)"
in_helper 'cat /scratch/backup.tar.gz' >"${work}/data.tar.gz"
in_helper 'rm -f /scratch/backup.tar.gz'
# Only root of the database pod can read the archive on the backup volume.
kubectl -n "${data}" exec -i postgres-0 -- sh -c "umask 077 && cat > '${archive}'" \
  <"${work}/data.tar.gz"
rm -f "${work}/data.tar.gz"
backups sh -c "cd /backups && umask 077 &&
  sha256sum '$(basename "${archive}")' > '$(basename "${archive}").sha256'"
stored_sum="$(backups cut -d ' ' -f 1 "${archive}.sha256")"
if [[ "${stored_sum}" != "${made_sum}" ]]; then
  echo "the archive on the backup volume is not the archive of the data pod" >&2
  exit 1
fi
entries="$(backups sh -c "tar -tzf '${archive}' | wc -l" | tr -d '[:space:]')"
echo "data backup written: ${archive}, ${entries} entries"
if [[ "${entries}" -lt 2 ]]; then
  echo "the data backup has no file" >&2
  exit 1
fi
written=true

start_server

retention_days="$(kubectl -n "${data}" get configmap backup-policy -o 'jsonpath={.data.retention_days}')"
backups find /backups -name 'connect-*' -mtime "+${retention_days}" -delete
backups sh -c 'ls -1 /backups | tail -6'

{
  echo "backup_file=${archive}"
  echo "database_file=${dump}"
  echo "entries=${entries}"
} >>"${OUTPUT_FILE}"
