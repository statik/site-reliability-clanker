#!/usr/bin/env bash
# Boots the core as a Nanos unikernel on one instance of Compute Engine and reads its serial
# console. It is the live check of slice 1a of the Google Cloud control plane (#388). The
# instance is Arm (the default), or with --arch amd64 an x86-64 one with virtio-net: the
# fallback for a Nanos whose gVNIC driver does not bring up the network on Arm.
#
# It builds the disk image of the core from this checkout (scripts/release/coreimage -cloud
# gcp -arch ARCH), or takes one with --asset and --info. It imports the image with `clanker gcp
# import-image`, the importer of the product, which needs no gcloud. Then it creates one
# instance with gcloud: no external address, no service account, the label
# clanker_env=<env>, and Shielded VM with vTPM and integrity monitoring when the image is
# UEFI-compatible; the x86-64 image boots without UEFI. Secure Boot stays off: the boot
# loader of Nanos is not signed. It reads the serial console until the core stands by,
# reports a failure, or the timeout passes.
#
# At the end, also after a failure or Ctrl-C, it deletes the instance, the image and the
# uploaded object, and names each one that stays.
#
# Usage: scripts/verify/gcp-core-boot-check.sh --project ID --zone ZONE --bucket NAME
#          --yes-create [--env NAME] [--arch arm64|amd64] [--nic virtio|gvnic]
#          [--machine-type TYPE] [--subnet NAME] [--timeout SECONDS] [--asset FILE --info FILE]
#
#   --arch          arm64 (default) or amd64. An asset from --asset must be of that arch.
#   --nic           gvnic for arm64 (Arm machine types need it); virtio for amd64.
#   --machine-type  arm64: c4a-standard-1, else t2a-standard-1 where the zone has no C4A.
#                   amd64: e2-small, with a pd-balanced boot disk.
#   --subnet        a subnet of the region of the zone; default the network "default".
#   --timeout       how long it reads the serial console, default 600.
#
# It needs gcloud with a sign-in that can use Cloud Storage and Compute Engine in the
# project, curl and Go. Without --asset it also needs ops, pnpm and a checkout with no
# change that is not committed, as scripts/verify/nanos-check.sh does. The instance costs a
# few cents for the minutes that it runs.
set -euo pipefail

usage() {
  sed -n '/^# Usage:/,/^# It needs/p' "$0" | sed '$d; s/^# \{0,1\}//' >&2
  exit 2
}

project="" zone="" bucket="" env="boot-check" machine_type="" subnet="" timeout=600
asset="" info="" confirmed="" arch="arm64" nic=""
while [ "$#" -gt 0 ]; do
  case "$1" in
  --project | --zone | --bucket | --env | --arch | --nic | --machine-type | --subnet | \
    --timeout | --asset | --info)
    [ "$#" -ge 2 ] || usage
    name="${1#--}"
    printf -v "${name//-/_}" '%s' "$2"
    shift 2
    ;;
  --yes-create)
    confirmed=yes
    shift
    ;;
  *) usage ;;
  esac
done
[ -n "${project}" ] && [ -n "${zone}" ] && [ -n "${bucket}" ] || usage
case "${arch}" in
arm64) nic="${nic:-gvnic}" ;;
amd64) nic="${nic:-virtio}" ;;
*) usage ;;
esac
case "${nic}" in
gvnic | virtio) ;;
*) usage ;;
esac
if [ "${arch}" = arm64 ] && [ "${nic}" = virtio ]; then
  echo "Arm machine types of Compute Engine have no virtio-net: use --nic gvnic" >&2
  usage
fi
# --asset and --info come together.
if [ -z "${asset}" ] && [ -n "${info}" ]; then usage; fi
if [ -n "${asset}" ] && [ -z "${info}" ]; then usage; fi
if [ -z "${confirmed}" ]; then
  echo "This check creates an image, an object in gs://${bucket} and one instance in the" \
    "project ${project}, zone ${zone}, and deletes them at the end. Give --yes-create to" \
    "run it." >&2
  exit 2
fi
[[ "${timeout}" =~ ^[1-9][0-9]*$ ]] || usage

repo="$(cd "$(dirname "$0")/../.." && pwd)"
for program in gcloud go curl; do
  command -v "${program}" >/dev/null || {
    echo "the program ${program} is not installed" >&2
    exit 1
  }
done

# The names of everything that the check creates, chosen before anything exists, so that the
# cleanup finds each one by its name.
name="clanker-boot-$(date -u +%Y%m%d-%H%M%S)"
object="gs://${bucket}/${name}.tar.gz"
work="$(mktemp -d)"
where=(--project "${project}" --zone "${zone}")
left=0

# remove deletes one resource with a gcloud command and accepts one that is not there.
# shellcheck disable=SC2329 # cleanup, the trap on EXIT, calls it.
remove() {
  local label=$1
  shift
  if gcloud "$@" --quiet >"${work}/remove.log" 2>&1; then
    echo "removed ${label}"
  elif grep -qiE 'not found|was not found|NOT_FOUND' "${work}/remove.log"; then
    echo "no ${label} to remove"
  else
    echo "LEFT: ${label} stays. Remove it with: gcloud $*"
    sed 's/^/  /' "${work}/remove.log"
    left=1
  fi
}

# remove_object deletes the uploaded object with the Storage JSON API. The importer deletes
# it too, so the check asks first and names the object only when it is still there. It does
# not use `gcloud storage`, which crashes in gcloud 575 (module 'ssl' has no attribute
# 'PROTOCOL_TLSv1').
# shellcheck disable=SC2329 # cleanup, the trap on EXIT, calls it.
remove_object() {
  local url code token
  url="https://storage.googleapis.com/storage/v1/b/${bucket}/o/${name}.tar.gz"
  if ! token="$(gcloud auth print-access-token 2>/dev/null)" || [ -z "${token}" ]; then
    echo "LEFT: object ${object} may stay: gcloud gave no token to look for it"
    left=1
    return
  fi
  printf 'Authorization: Bearer %s\n' "${token}" >"${work}/auth"
  code="$(curl -sS -o "${work}/object.log" -w '%{http_code}' -H "@${work}/auth" \
    "${url}?fields=name" 2>"${work}/curl.log")" || code="000"
  if [ "${code}" = 404 ]; then
    echo "no object ${object} to remove"
    return
  fi
  if [ "${code}" = 200 ]; then
    code="$(curl -sS -o "${work}/object.log" -w '%{http_code}' -X DELETE -H "@${work}/auth" \
      "${url}" 2>"${work}/curl.log")" || code="000"
    if [ "${code}" = 204 ]; then
      echo "removed object ${object}"
      return
    fi
  fi
  echo "LEFT: object ${object} stays (the Storage API answered ${code}). Remove it with:" \
    "curl -X DELETE -H \"Authorization: Bearer \$(gcloud auth print-access-token)\" ${url}"
  sed 's/^/  /' "${work}/object.log" "${work}/curl.log"
  left=1
}

# shellcheck disable=SC2329 # the trap on EXIT calls it.
cleanup() {
  local code=$?
  trap - EXIT
  echo "== delete the instance, the image and the object"
  remove "instance ${name}" compute instances delete "${name}" "${where[@]}"
  remove "image ${name}" compute images delete "${name}" --project "${project}"
  remove_object
  if [ "${left}" -ne 0 ]; then code=1; fi
  rm -f "${work}/auth"
  if ! command -v trash >/dev/null || ! trash "${work}"; then echo "the files are in ${work}"; fi
  exit "${code}"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

echo "== check the sign-in of gcloud and the machine type in ${zone}"
gcloud auth print-access-token >/dev/null 2>"${work}/token.log" || {
  cat "${work}/token.log" >&2
  echo "RESULT: gcloud has no sign-in. Run 'gcloud auth login' first." >&2
  exit 1
}
if [ "${arch}" = amd64 ]; then
  machine_type="${machine_type:-e2-small}"
  disk_type=pd-balanced
  case "${machine_type}" in
  c4a-* | t2a-*)
    echo "RESULT: ${machine_type} is an Arm machine type: use --arch arm64" >&2
    exit 1
    ;;
  esac
else
  if [ -z "${machine_type}" ]; then
    for candidate in c4a-standard-1 t2a-standard-1; do
      if gcloud compute machine-types describe "${candidate}" "${where[@]}" >/dev/null 2>&1; then
        machine_type="${candidate}"
        break
      fi
    done
    [ -n "${machine_type}" ] || {
      echo "RESULT: the zone ${zone} has neither c4a-standard-1 nor t2a-standard-1" >&2
      exit 1
    }
  fi
  # C4A boots only from Hyperdisk Balanced, T2A only from Persistent Disk.
  case "${machine_type}" in
  c4a-*) disk_type=hyperdisk-balanced ;;
  t2a-*) disk_type=pd-balanced ;;
  *)
    echo "RESULT: ${machine_type} is not an Arm machine type of C4A or T2A" >&2
    exit 1
    ;;
  esac
fi
echo "architecture ${arch}, machine type ${machine_type}, boot disk ${disk_type}, nic ${nic}"

cd "${repo}"
if [ -z "${asset}" ]; then
  echo "== build the disk image of the core for Google Cloud"
  if [ -n "$(git status --porcelain)" ]; then
    echo "the checkout has changes that are not committed; the bundle holds only committed" \
      "files" >&2
    exit 1
  fi
  ops="$(command -v ops || echo "${HOME}/.ops/bin/ops")"
  make bundle >"${work}/bundle.log" 2>&1 || {
    tail -n 20 "${work}/bundle.log" >&2
    echo "RESULT: make bundle failed" >&2
    exit 1
  }
  CGO_ENABLED=0 GOOS=linux GOARCH="${arch}" go build -tags bundle -trimpath \
    -o "${work}/clanker-linux-${arch}" ./cmd/clanker
  asset="${work}/clanker-core-gcp-${arch}.tar.gz"
  info="${work}/gcp.json"
  go run ./scripts/release/coreimage -cloud gcp -arch "${arch}" -ops "${ops}" \
    -work "${work}/image" -binary "${work}/clanker-linux-${arch}" -out "${asset}" \
    -info "${info}"
fi
go build -o "${work}/clanker" ./cmd/clanker

echo "== import the image ${name} with clanker gcp import-image"
# A token lives about an hour, so it is fetched after the build, just before the import.
token="$(gcloud auth print-access-token)"
GOOGLE_OAUTH_ACCESS_TOKEN="${token}" "${work}/clanker" gcp import-image --project "${project}" \
  --bucket "${bucket}" --image "${name}" --env "${env}" --arch "${arch}" --nic "${nic}" \
  --asset "${asset}" --info "${info}"

shielded=()
features="$(gcloud compute images describe "${name}" --project "${project}" \
  --format='value(guestOsFeatures[].type)')"
if [[ "${features}" == *UEFI_COMPATIBLE* ]]; then
  shielded=(--shielded-vtpm --shielded-integrity-monitoring --no-shielded-secure-boot)
fi
echo "guest OS features ${features}; Shielded VM flags: ${shielded[*]:-none}"

echo "== create the instance ${name}"
interface="nic-type=GVNIC,no-address"
if [ "${nic}" = virtio ]; then interface="nic-type=VIRTIO_NET,no-address"; fi
if [ -n "${subnet}" ]; then interface="${interface},subnet=${subnet}"; fi
gcloud compute instances create "${name}" "${where[@]}" --machine-type "${machine_type}" \
  --image "${name}" --image-project "${project}" --boot-disk-type "${disk_type}" \
  --boot-disk-size 10GB --network-interface "${interface}" --no-service-account --no-scopes \
  --labels "clanker_env=${env}" ${shielded[@]+"${shielded[@]}"}

# The lines of the core (cmd/clanker/gcpcore.go) in the text log on the serial console.
started='msg="the core started"'
metadata='msg="the metadata server answers"'
no_metadata='msg="the metadata server does not answer"'
dns='msg="DNS answers"'
no_dns='msg="DNS does not answer"'
standby='msg="the control plane stands by"'
failed='the control plane waits .* before it stops'

echo "== read the serial console for up to ${timeout} s"
serial="${work}/serial.log"
deadline=$(($(date +%s) + timeout))
while [ "$(date +%s)" -lt "${deadline}" ]; do
  gcloud compute instances get-serial-port-output "${name}" "${where[@]}" --port 1 \
    >"${serial}" 2>/dev/null || true
  if grep -qF "${standby}" "${serial}" || grep -qE "${failed}" "${serial}"; then break; fi
  sleep 10
done

echo "== the serial console"
grep -E 'Nanos|en[0-9]: assigned|GVE|NVMe|clanker:' "${serial}" | head -n 20 || true
grep -F -e "${started}" -e "${metadata}" -e "${no_metadata}" -e "${dns}" -e "${no_dns}" \
  -e "${standby}" "${serial}" | head -n 8 || true
if ! grep -qF "${started}" "${serial}"; then
  echo "the last lines of the serial console:"
  tail -n 40 "${serial}"
  echo "RESULT: the core did not start on ${machine_type} within ${timeout} s"
  exit 1
fi
if grep -qF "${metadata}" "${serial}" && grep -qF "${dns}" "${serial}" &&
  grep -qF "${standby}" "${serial}"; then
  echo "RESULT: the core booted on ${machine_type}, the metadata server and DNS answered," \
    "and it stands by"
  exit 0
fi
echo "RESULT: the core started on ${machine_type}, but the metadata server or DNS did not" \
  "answer, or it did not stand by: see the lines above"
exit 1
