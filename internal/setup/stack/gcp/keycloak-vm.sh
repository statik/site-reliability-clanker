#!/bin/bash
# The startup script of the VM of Keycloak (keycloak.tf), which runs at each boot of
# Container-Optimized OS. It mounts the disk of the file database, reads the secrets of
# Keycloak from Secret Manager with the token of the account of the VM, and runs the image of
# Keycloak with keycloak-start.sh as its entry point.
#
# The VM gets its settings as metadata attributes: keycloak-image, keycloak-registry,
# keycloak-data-device, keycloak-start, keycloak-realm, keycloak-realm-vars,
# keycloak-environment (lines NAME=value) and keycloak-secrets (lines NAME=reference of a
# secret version). A secret never reaches the disk: it is an argument of docker run.
#
# The stack opens no SSH port, so after docker run the script watches the container for
# watch_seconds and writes what it sees to the serial console, in lines that start with
# "keycloak-vm:". The output of the container is also in Cloud Logging (google-logging-enabled).
set -euo pipefail

metadata=http://metadata.google.internal/computeMetadata/v1
mount_point=/mnt/disks/keycloak
watch_seconds=180

metadata_get() {
  curl --silent --show-error --fail --header 'Metadata-Flavor: Google' "${metadata}/$1"
}

attribute() {
  metadata_get "instance/attributes/$1"
}

mount_data_disk() {
  local device
  device="/dev/disk/by-id/google-$(attribute keycloak-data-device)"
  if ! blkid "${device}" >/dev/null; then
    mkfs.ext4 -q -F "${device}"
  fi
  mkdir -p "${mount_point}"
  if ! mountpoint -q "${mount_point}"; then
    mount -o discard,defaults "${device}" "${mount_point}"
  fi
  # Keycloak runs as the user 1000 of the image.
  chown 1000:0 "${mount_point}"
}

# Prints the lines of a metadata attribute, each one ended by a newline. OpenTofu joins the
# lines of an attribute with newlines and adds none after the last one, and read drops a last
# line without one.
attribute_lines() {
  local text
  text="$(attribute "$1")"
  if [[ -n "${text}" ]]; then
    printf '%s\n' "${text}"
  fi
}

secret_value() {
  local token
  token="$(metadata_get instance/service-accounts/default/token |
    sed -n 's/.*"access_token" *: *"\([^"]*\)".*/\1/p')"
  curl --silent --show-error --fail --header "Authorization: Bearer ${token}" \
    "https://secretmanager.googleapis.com/v1/$1:access" |
    sed -n 's/.*"data" *: *"\([^"]*\)".*/\1/p' | base64 -d
}

say() {
  echo "keycloak-vm: $*" | tee /dev/console
}

# Prints the lines of stdin, with the values of the secrets in "$@" replaced by ***.
mask() {
  local line value
  while IFS= read -r line; do
    for value in "$@"; do
      if [[ -n "${value}" ]]; then
        line="${line//"${value}"/***}"
      fi
    done
    say "${line}"
  done
}

report_failure() {
  local state
  local format='status={{.State.Status}} exit-code={{.State.ExitCode}}'
  format+=' restarts={{.RestartCount}} oom-killed={{.State.OOMKilled}}'
  state="$(docker inspect --format "${format}" keycloak)"
  say "the container is not stable: ${state}. Last 60 lines of its log follow."
  docker logs --tail 60 keycloak 2>&1 | mask "$@"
}

# Watches the container for watch_seconds: it reports the first moment that Keycloak is ready,
# and the state and the log of a container that exits or restarts. The values of the secrets
# are in "$@".
watch_container() {
  local elapsed=0 ready=false state
  while ((elapsed < watch_seconds)); do
    sleep 5
    elapsed=$((elapsed + 5))
    state="$(docker inspect --format '{{.State.Status}} {{.RestartCount}}' keycloak)"
    if [[ "${state}" != "running 0" ]]; then
      report_failure "$@"
      return 0
    fi
    if [[ "${ready}" == false ]] && curl --silent --fail --output /dev/null \
      http://localhost:8080/realms/clanker/.well-known/openid-configuration; then
      ready=true
      say "Keycloak is ready after ${elapsed} seconds."
    fi
  done
  say "the container ran for ${watch_seconds} seconds without a restart (ready=${ready})."
}

main() {
  local image registry line name reference value
  local -a secret_values=()
  image="$(attribute keycloak-image)"
  registry="$(attribute keycloak-registry)"
  mount_data_disk

  # Docker reads its configuration from this directory: the home of root on COS is read-only.
  export DOCKER_CONFIG=/var/lib/keycloak-docker
  mkdir -p "${DOCKER_CONFIG}"
  printf '{"credHelpers":{"%s":"gcr"}}\n' "${registry}" >"${DOCKER_CONFIG}/config.json"

  local -a settings=(-e "REALM_JSON=$(attribute keycloak-realm)")
  while IFS= read -r line; do
    settings+=(-e "${line}")
  done < <(attribute_lines keycloak-environment)
  while IFS='=' read -r name reference; do
    value="$(secret_value "${reference}")"
    secret_values+=("${value}")
    settings+=(-e "${name}=${value}")
  done < <(attribute_lines keycloak-secrets)

  local -a realm_vars
  read -r -a realm_vars <<<"$(attribute keycloak-realm-vars)"

  docker pull "${image}"
  docker rm --force keycloak >/dev/null 2>&1 || true
  docker run --detach --name keycloak --restart=on-failure:10 \
    --publish 8080:8080 --volume "${mount_point}:/opt/keycloak/data" \
    "${settings[@]}" --entrypoint /bin/bash "${image}" \
    -c "$(attribute keycloak-start)" keycloak-start "${realm_vars[@]}"
  say "the container started."
  watch_container "${secret_values[@]}"
}

# The tests source this file to call its functions.
if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
  main
fi
