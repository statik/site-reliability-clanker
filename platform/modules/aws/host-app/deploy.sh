#!/usr/bin/env bash
# The steps of a host pack on its host (docs/PACKS.md E.5 and E.6). The deploy document of
# 50-app writes this script and the plan of the pack onto the host, and Run Command runs
# them as root:
#
#   deploy.sh STEP VOLUME PLAN
#
# VOLUME is the ID of the data volume, which `clanker host run` finds. This version has the
# step install:
#
#   1. mount the data volume at the data path; make a file system only on an empty volume;
#   2. let only root reach the instance metadata address;
#   3. write the environment file of the units with the database password;
#   4. write the configuration files of the pack and a drop-in for each unit;
#   5. install the packages of the release record, each checked by its SHA-256, and hold
#      them;
#   6. start the units, wait for the first HTTP check of the pack on the loopback address,
#      and check the installed version;
#   7. run the hook after_start of the pack.
#
# Systems Manager keeps the first 24,000 characters of the output. The output of apt and
# dpkg goes to the log of the step on the host; a failure prints its last lines. Nothing
# prints the database password.

set -Eeuo pipefail
umask 022

readonly imds=http://169.254.169.254
readonly guard_unit=clanker-metadata-guard.service
readonly ready_seconds=600
readonly apt=(apt-get -q -y -o DPkg::Lock::Timeout=600 -o Dpkg::Use-Pty=0)

step=$1
volume_id=$2
plan=$3

# The plan of the pack.
pack="" version="" data_path="" port="" ping_path="" region=""
password_variable="" password_parameter="" hook_after_start=""
units=() packages=() runtimes=() files=()

# The state of the step.
state="" log="" env_file="" installed=0

say() { printf '==> %s\n' "$*"; }

fail() {
  printf 'clanker: %s\n' "$*" >&2
  exit 1
}

# on_error prints the end of the log of the step when a command fails.
on_error() {
  local status=$?
  if [[ -n $log && -s $log ]]; then
    printf -- '--- the last lines of %s\n' "$log" >&2
    tail -n 40 "$log" | cut -c 1-300 >&2
  fi
  exit "$status"
}

# quietly runs a command with its output in the log of the step.
quietly() {
  "$@" >>"$log" 2>&1
}

read_plan() {
  local kind a b c d
  while read -r kind a b c d; do
    case $kind in
    pack) pack=$a ;;
    version) version=$a ;;
    data) data_path=$a ;;
    port) port=$a ;;
    ping) ping_path=$a ;;
    region) region=$a ;;
    unit) units+=("$a") ;;
    password) password_variable=$a password_parameter=$b ;;
    package) packages+=("$a $b $c $d") ;;
    runtime) runtimes+=("$a $b $c $d") ;;
    file) files+=("$a $b $c") ;;
    after_start) hook_after_start=$a ;;
    *) fail "the plan $plan has a line of the kind $kind, which this script does not read" ;;
    esac
  done <"$plan"
  if [[ -z $pack || -z $version || -z $data_path || -z $port || -z $ping_path ||
    -z $region || ${#units[@]} -eq 0 || ${#packages[@]} -eq 0 ]]; then
    fail "the plan $plan has no pack, version, data path, port, check, region, unit or package"
  fi
}

# wait_for_boot waits until cloud-init has finished, so that apt is free.
wait_for_boot() {
  if command -v cloud-init >/dev/null; then
    timeout 600 cloud-init status --wait >/dev/null || true
  fi
}

# data_device prints the device of the data volume. On a Nitro instance, udev names an EBS
# volume by its ID without the dash.
data_device() {
  local link=/dev/disk/by-id/nvme-Amazon_Elastic_Block_Store_${volume_id//-/} waited=0
  until [[ -e $link ]]; do
    if ((waited >= 300)); then
      fail "the data volume $volume_id is not on the host: $link is not there after 300 s"
    fi
    sleep 5
    waited=$((waited + 5))
  done
  readlink -f "$link"
}

# mount_data mounts the data volume at the data path. It mounts the volume only on an empty
# directory, so that it never hides data on the root disk, and makes a file system only
# when the volume has no file system and no partition table.
mount_data() {
  local device uuid source
  device=$(data_device)
  if mountpoint -q "$data_path"; then
    source=$(findmnt -n -o SOURCE --mountpoint "$data_path")
    if [[ $(readlink -f "$source") != "$device" ]]; then
      fail "$data_path is a mount of $source, not of the data volume $volume_id"
    fi
  elif [[ -d $data_path && -n $(ls -A "$data_path") ]]; then
    fail "$data_path has files on the root disk; the data volume would hide them"
  fi
  make_file_system "$device"
  uuid=$(blkid -p -o value -s UUID "$device")
  write_fstab "$uuid"
  if ! mountpoint -q "$data_path"; then
    mkdir -p "$data_path"
    mount "$data_path"
  fi
  say "The data volume $volume_id is at $data_path"
}

# make_file_system makes an ext4 file system on a volume that has no file system and no
# partition table, and refuses any file system but ext4.
make_file_system() {
  local device=$1 type
  type=$(blkid -p -o value -s TYPE "$device" || true)
  if [[ -z $type ]]; then
    if [[ -n $(blkid -p -o value -s PTTYPE "$device" || true) ]]; then
      fail "the data volume $volume_id has a partition table and no file system"
    fi
    say "Make a file system on the new data volume $volume_id"
    quietly mkfs.ext4 -q -L clanker-data "$device"
    type=ext4
  fi
  if [[ $type != ext4 ]]; then
    fail "the data volume $volume_id has the file system $type, not ext4"
  fi
}

# write_fstab mounts the volume at each boot. nofail lets the machine start without it;
# the drop-in of each unit then keeps the unit stopped.
write_fstab() {
  local uuid=$1
  awk -v path="$data_path" '$2 != path' /etc/fstab >/etc/fstab.clanker
  printf 'UUID=%s %s ext4 defaults,nofail 0 2\n' "$uuid" "$data_path" >>/etc/fstab.clanker
  mv /etc/fstab.clanker /etc/fstab
  systemctl daemon-reload
}

# guard_metadata lets only root reach the instance metadata address, at once and at each
# boot before the units start, so that content that the application runs cannot take the
# credentials of the instance (docs/PACKS.md E.4).
guard_metadata() {
  if ! command -v iptables >/dev/null; then
    quietly "${apt[@]}" install iptables
  fi
  cat >/usr/local/sbin/clanker-metadata-guard <<'GUARD'
#!/bin/sh
# Only root reaches the instance metadata address. Written by the deploy step of clanker.
set -eu
if ! iptables -w -C OUTPUT -d 169.254.169.254/32 -m owner ! --uid-owner 0 -j REJECT \
  2>/dev/null; then
  iptables -w -I OUTPUT 1 -d 169.254.169.254/32 -m owner ! --uid-owner 0 -j REJECT
fi
GUARD
  chmod 0755 /usr/local/sbin/clanker-metadata-guard
  cat >"/etc/systemd/system/$guard_unit" <<'UNIT'
[Unit]
Description=Only root reaches the instance metadata address
DefaultDependencies=no
After=local-fs.target
Before=network-pre.target
Wants=network-pre.target

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/local/sbin/clanker-metadata-guard

[Install]
WantedBy=multi-user.target
UNIT
  systemctl daemon-reload
  quietly systemctl enable "$guard_unit"
  # A start does nothing when the unit is active, and a restart would stop the units that
  # require it. The script puts the rule in place now in either case.
  systemctl start "$guard_unit"
  /usr/local/sbin/clanker-metadata-guard
  iptables -w -C OUTPUT -d 169.254.169.254/32 -m owner ! --uid-owner 0 -j REJECT ||
    fail "the rule that guards the metadata address is not in place"
  say "Only root reaches the instance metadata address"
}

# metadata reads a path of the instance metadata with a token. The token goes to curl on
# standard input, not on its command line.
metadata() {
  printf 'header = "X-aws-ec2-metadata-token: %s"\n' "$1" |
    curl -fsS --max-time 5 -K - "$imds$2"
}

# credentials_config turns the credentials of the instance into a configuration of curl.
read -r -d '' credentials_config <<'PY' || true
import json, sys
c = json.load(sys.stdin)
print('user = "%s:%s"' % (c["AccessKeyId"], c["SecretAccessKey"]))
print('header = "x-amz-security-token: %s"' % c["Token"])
PY

# environment_file writes the answer of GetParameter as VARIABLE=VALUE into a file of mode
# 0600. It prints the error of Systems Manager, never the value.
read -r -d '' environment_file <<'PY' || true
import json, os, re, sys
variable, path = sys.argv[1], sys.argv[2]
try:
    answer = json.load(sys.stdin)
except ValueError:
    sys.exit("clanker: the answer of Systems Manager is not JSON")
if "Parameter" not in answer:
    sys.exit("clanker: Systems Manager refused the read of the database password: %s %s"
             % (answer.get("__type", ""), answer.get("message", answer.get("Message", ""))))
value = answer["Parameter"]["Value"]
if not re.fullmatch(r"[A-Za-z0-9._~+/=-]{8,512}", value):
    sys.exit("clanker: the database password has a character that an environment file "
             "cannot hold")
fd = os.open(path + ".new", os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
with os.fdopen(fd, "w") as out:
    out.write("%s=%s\n" % (variable, value))
os.replace(path + ".new", path)
PY

# write_password reads the database password from the parameter of the host with the
# credentials of the instance, signed by curl, and writes the environment file of the
# units. The host has no AWS CLI.
write_password() {
  local token role body
  mkdir -p "$(dirname "$env_file")"
  chmod 0700 "$(dirname "$env_file")"
  if [[ -z $password_variable ]]; then
    : >"$env_file"
    chmod 0600 "$env_file"
    return
  fi
  token=$(curl -fsS --max-time 5 -X PUT -H 'X-aws-ec2-metadata-token-ttl-seconds: 300' \
    "$imds/latest/api/token")
  role=$(metadata "$token" /latest/meta-data/iam/security-credentials/)
  body=$(printf '{"Name":"%s","WithDecryption":true}' "$password_parameter")
  metadata "$token" "/latest/meta-data/iam/security-credentials/$role" |
    python3 -I -c "$credentials_config" |
    curl -sS --fail-with-body --max-time 20 -K - --aws-sigv4 "aws:amz:$region:ssm" \
      -H 'Content-Type: application/x-amz-json-1.1' \
      -H 'X-Amz-Target: AmazonSSM.GetParameter' \
      --data-binary "$body" "https://ssm.$region.amazonaws.com/" |
    python3 -I -c "$environment_file" "$password_variable" "$env_file"
  say "The units get the database password in $password_variable"
}

# write_files writes the configuration files of the pack, owned by root with their mode.
write_files() {
  local entry target mode content temporary
  for entry in "${files[@]}"; do
    read -r target mode content <<<"$entry"
    mkdir -p "$(dirname "$target")"
    temporary=$(mktemp "$target.XXXXXX")
    printf '%s' "$content" | base64 -d >"$temporary"
    chown root:root "$temporary"
    chmod "$mode" "$temporary"
    mv -f "$temporary" "$target"
    say "Wrote $target"
  done
}

# write_dropins makes each unit wait for the data volume and the guard of the metadata
# address, and gives it the environment file. The package of the application can write
# its unit again at each install; a drop-in stays.
write_dropins() {
  local unit
  for unit in "${units[@]}"; do
    mkdir -p "/etc/systemd/system/$unit.d"
    {
      printf '[Unit]\nRequiresMountsFor=%s\n' "$data_path"
      printf 'Requires=%s\nAfter=%s\n\n' "$guard_unit" "$guard_unit"
      printf '[Service]\nEnvironmentFile=%s\n' "$env_file"
    } >"/etc/systemd/system/$unit.d/clanker.conf"
  done
  systemctl daemon-reload
}

# installed_package prints the Debian package that this step installed from the file with
# the SHA-256, when it is still installed.
installed_package() {
  local marker=$state/installed/$1 package status
  if [[ ! -s $marker ]]; then
    return 1
  fi
  package=$(<"$marker")
  # shellcheck disable=SC2016 # ${db:Status-Status} is a field of dpkg-query, not of bash.
  status=$(dpkg-query -W -f '${db:Status-Status}' "$package" 2>/dev/null || true)
  if [[ $status != installed ]]; then
    return 1
  fi
  printf '%s' "$package"
}

# install_deb downloads one Debian package over HTTPS, checks its SHA-256, installs it with
# apt, which takes the dependencies from the signed archive of Ubuntu, and holds it. The
# name of the package comes from the file: a runtime has a name of its own in the record.
install_deb() {
  local what=$1 name=$2 url=$3 sum=$4 file package
  file=/var/cache/clanker/$sum.deb
  mkdir -p /var/cache/clanker "$state/installed"
  say "Download the $what $name"
  curl -fsSL --proto '=https' --tlsv1.2 --retry 3 --max-time 1800 -o "$file" "$url"
  if ! printf '%s  %s\n' "$sum" "$file" | sha256sum --check --status; then
    rm -f "$file"
    fail "the SHA-256 of $url is not $sum"
  fi
  package=$(dpkg-deb --field "$file" Package)
  if dpkg-query -W "$package" >/dev/null 2>&1; then
    quietly apt-mark unhold "$package"
  fi
  say "Install the $what $name: the package $package"
  DEBIAN_FRONTEND=noninteractive quietly "${apt[@]}" install "$file"
  quietly apt-mark hold "$package"
  rm -f "$file"
  printf '%s\n' "$package" >"$state/installed/$sum"
}

# install_debs installs the Debian packages of a list for the architecture of the host. A
# package that this step installed before from the same SHA-256 is kept. It counts each
# install in installed.
install_debs() {
  local what=$1 arch entry name item_arch url sum updated=0
  shift
  arch=$(dpkg --print-architecture)
  for entry in "$@"; do
    read -r name item_arch url sum <<<"$entry"
    if [[ $item_arch != "$arch" ]]; then
      continue
    fi
    if installed_package "$sum" >/dev/null; then
      say "Keep the $what $name"
      continue
    fi
    if ((updated == 0)); then
      quietly "${apt[@]}" update
      updated=1
    fi
    install_deb "$what" "$name" "$url" "$sum"
    installed=$((installed + 1))
  done
}

# has_arch reports whether a list of packages has one for the architecture of the host.
has_arch() {
  local arch entry name item_arch rest
  arch=$(dpkg --print-architecture)
  for entry in "$@"; do
    read -r name item_arch rest <<<"$entry"
    if [[ $item_arch == "$arch" ]]; then
      return 0
    fi
  done
  return 1
}

# install_release installs the runtimes, then the packages of the application. installed
# is the number of packages of the application that it installed.
install_release() {
  has_arch "${packages[@]}" ||
    fail "the release $version has no package for $(dpkg --print-architecture)"
  if ((${#runtimes[@]} > 0)); then
    install_debs runtime "${runtimes[@]}"
  fi
  installed=0
  install_debs package "${packages[@]}"
}

# start_units starts the units. The package of the application can start them when it is
# installed; then a start does nothing. Without a new package the files can have changed,
# so the units start again.
start_units() {
  quietly systemctl enable "${units[@]}"
  if ((installed > 0)); then
    say "Start ${units[*]}"
    systemctl start "${units[@]}"
  else
    say "Restart ${units[*]}"
    systemctl restart "${units[@]}"
  fi
}

# wait_ready waits until the first HTTP check of the pack answers on the loopback address.
wait_ready() {
  local url=http://127.0.0.1:$port$ping_path waited=0
  until curl -fs -o /dev/null --max-time 5 "$url" 2>/dev/null; do
    if ((waited >= ready_seconds)); then
      systemctl --no-pager --lines=0 status "${units[@]}" || true
      journalctl --no-pager -n 30 "${units[@]/#/--unit=}" || true
      fail "$url did not answer in $ready_seconds s"
    fi
    sleep 5
    waited=$((waited + 5))
  done
  say "$url answers"
}

# check_versions checks that each package of the release for this host is installed with
# the version of the release, or with a Debian revision of it.
check_versions() {
  local arch entry name item_arch url sum package have
  arch=$(dpkg --print-architecture)
  for entry in "${packages[@]}"; do
    read -r name item_arch url sum <<<"$entry"
    if [[ $item_arch != "$arch" ]]; then
      continue
    fi
    package=$(installed_package "$sum") || fail "the package $name of $url is not installed"
    # shellcheck disable=SC2016 # ${Version} is a field of dpkg-query, not of bash.
    have=$(dpkg-query -W -f '${Version}' "$package")
    if [[ $have != "$version" && $have != "$version"-* ]]; then
      fail "the package $package has the version $have, not $version"
    fi
    say "The package $package $have is installed and held"
  done
}

# run_hook runs the hook after_start of the pack as root, with FIRST_START=1 the first time.
run_hook() {
  local hook=$state/after_start first=0
  if [[ -z $hook_after_start ]]; then
    return
  fi
  printf '%s' "$hook_after_start" | base64 -d >"$hook"
  chmod 0700 "$hook"
  if [[ ! -e $state/started ]]; then
    first=1
  fi
  say "Run the hook after_start of $pack (FIRST_START=$first)"
  if ! FIRST_START=$first "$hook"; then
    fail "the hook after_start of $pack failed"
  fi
  : >"$state/started"
}

install_step() {
  wait_for_boot
  mount_data
  guard_metadata
  write_password
  write_files
  write_dropins
  install_release
  start_units
  wait_ready
  check_versions
  run_hook
  say "The step install of $pack $version ended"
}

main() {
  if [[ ! $volume_id =~ ^vol-[0-9a-f]{8,17}$ ]]; then
    fail "the data volume $volume_id is not the ID of a volume"
  fi
  read_plan
  state=/var/lib/clanker/$pack
  log=/var/log/clanker-$pack-deploy.log
  env_file=/etc/clanker/$pack/environment
  mkdir -p "$state"
  chmod 0700 "$state"
  printf -- '--- %s %s of %s\n' "$(date -u +%FT%TZ)" "$step" "$pack" >>"$log"
  trap on_error ERR
  case $step in
  install) install_step ;;
  *) fail "the step $step is not built" ;;
  esac
}

main
