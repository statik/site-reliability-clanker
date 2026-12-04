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
set -euo pipefail

metadata=http://metadata.google.internal/computeMetadata/v1
mount_point=/mnt/disks/keycloak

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

secret_value() {
  local token
  token="$(metadata_get instance/service-accounts/default/token |
    sed -n 's/.*"access_token" *: *"\([^"]*\)".*/\1/p')"
  curl --silent --show-error --fail --header "Authorization: Bearer ${token}" \
    "https://secretmanager.googleapis.com/v1/$1:access" |
    sed -n 's/.*"data" *: *"\([^"]*\)".*/\1/p' | base64 -d
}

main() {
  local image registry line name reference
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
  done < <(attribute keycloak-environment)
  while IFS='=' read -r name reference; do
    settings+=(-e "${name}=$(secret_value "${reference}")")
  done < <(attribute keycloak-secrets)

  local -a realm_vars
  read -r -a realm_vars <<<"$(attribute keycloak-realm-vars)"

  docker pull "${image}"
  docker rm --force keycloak >/dev/null 2>&1 || true
  docker run --detach --name keycloak --restart=unless-stopped \
    --publish 8080:8080 --volume "${mount_point}:/opt/keycloak/data" \
    "${settings[@]}" --entrypoint /bin/bash "${image}" \
    -c "$(attribute keycloak-start)" keycloak-start "${realm_vars[@]}"
}

main
