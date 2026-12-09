#!/usr/bin/env bash
# Prove that the newest backup of the runbook data-backup restores, without a change to
# Connect: restore its database dump into a scratch database and its archive into a scratch
# directory of the data pod, check both, then remove them. The definition restore-drill.json
# declares the outputs that this script writes to OUTPUT_FILE.
set -euo pipefail

data="${TARGET_DATA:?is empty: on a cloud the platform has no backup volume for the data directory}"
namespace="${TARGET_APPLICATION:?is empty: the control plane sets the namespace of the application}"
helper="connect-data-0"
scratch="connect_restore_drill"

# The archive goes from the backup volume to the data pod through a file of this job that
# only its user can read. kubectl exec loses the standard input that another kubectl exec
# writes into a pipe.
umask 077
work="$(mktemp -d)"

backups() {
  kubectl -n "${data}" exec postgres-0 -- "$@"
}

in_helper() {
  kubectl -n "${namespace}" exec -i "${helper}" -- sh -c "set -eu; $1"
}

finish() {
  rm -f "${work}/data.tar.gz"
  rmdir "${work}"
  backups dropdb -U postgres --if-exists "${scratch}" || true
  in_helper 'rm -rf /scratch/restore /scratch/drill.tar.gz' </dev/null || true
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
echo "restoring ${dump} into the scratch database ${scratch} and ${archive} into /scratch"

# The database.
backups dropdb -U postgres --if-exists "${scratch}"
backups createdb -U postgres "${scratch}"
backups pg_restore -U postgres -d "${scratch}" --no-owner --exit-on-error "${dump}"
listed="$(backups sh -c "pg_restore --list '${dump}' |
  grep -E '^[0-9]+; [0-9]+ [0-9]+ TABLE ' | grep -c -v ' TABLE DATA '")"
tables="$(backups psql -U postgres -d "${scratch}" -At -c \
  "SELECT count(*) FROM pg_tables WHERE schemaname NOT IN ('pg_catalog', 'information_schema')")"
echo "database: the dump lists ${listed} tables, the scratch database has ${tables}"
if [[ "${tables}" -eq 0 || "${tables}" -ne "${listed}" ]]; then
  echo "restore drill failed: the scratch database does not have the tables of the dump" >&2
  exit 1
fi

# The data directory. The archive holds the licence file and the key of the encrypted
# settings, so no step prints its file names.
backups cat "${archive}" >"${work}/data.tar.gz"
in_helper 'cat > /scratch/drill.tar.gz' <"${work}/data.tar.gz"
rm -f "${work}/data.tar.gz"
copied_sum="$(in_helper 'sha256sum /scratch/drill.tar.gz' </dev/null | cut -d ' ' -f 1)"
if [[ "${copied_sum}" != "${stored_sum}" ]]; then
  echo "restore drill failed: the copy in the data pod is not the archive of the backup" >&2
  exit 1
fi
in_helper 'rm -rf /scratch/restore && mkdir /scratch/restore &&
  tar -xzf /scratch/drill.tar.gz -C /scratch/restore --numeric-owner' </dev/null
listed="$(in_helper 'tar -tzf /scratch/drill.tar.gz | wc -l' </dev/null | tr -d '[:space:]')"
entries="$(in_helper 'find /scratch/restore -mindepth 1 | wc -l' </dev/null | tr -d '[:space:]')"
echo "data directory: the archive lists ${listed} entries, ${entries} restored"
# The archive of "." lists the directory "./" itself too.
if [[ "${entries}" -eq 0 || $((entries + 1)) -ne "${listed}" ]]; then
  echo "restore drill failed: the restored directory does not have the entries of the archive" >&2
  exit 1
fi

# Without the key of the encrypted settings, Connect cannot read the encrypted settings and
# records of its database. The restored key must be the key of the server.
key="db/secret.key"
if ! in_helper "test -s /scratch/restore/${key}" </dev/null; then
  echo "restore drill failed: the restored directory has no ${key}" >&2
  exit 1
fi
if ! in_helper "cmp -s /scratch/restore/${key} /data/${key}" </dev/null; then
  echo "restore drill failed: the restored ${key} is not the key of the server" >&2
  exit 1
fi
echo "the restored ${key} is the key of the server"

echo "restore drill passed; the scratch database and directory are removed at the end"
{
  echo "backup_file=${archive}"
  echo "tables=${tables}"
  echo "entries=${entries}"
} >>"${OUTPUT_FILE}"
