#!/usr/bin/env bash
# The steps of a host pack on its host (docs/PACKS.md E.5, E.6 and E.12). The deploy
# document of 50-app writes this script and the plan of the pack onto the host, and Run
# Command runs them as root:
#
#   deploy.sh STEP VOLUME PLAN
#
# VOLUME is the ID of the data volume, which `clanker host run` finds. The step install:
#
#   1. mount the data volume at the data path; make a file system only on an empty volume;
#   2. let only root reach the instance metadata address;
#   3. write the environment file of the units with the database password;
#   4. write the configuration files of the pack and a drop-in for each unit;
#   5. install the packages of the release record, each checked by its SHA-256, with the
#      install variables of the pack, and hold them;
#   6. start the units, wait for the first HTTP check of the pack on the loopback address,
#      and check the installed version;
#   7. print the status of the licence manager of the application, when it has one;
#   8. run the hook after_start of the pack.
#
# The step licence runs after the step install when the core gave inputs, such as a licence:
#
#   1. read the inputs of the pack from their parameters;
#   2. stop the units; write a licence file into the data directory, or activate a licence
#      key with the licence manager of the application; start the units;
#   3. wait for the first check, and fail when the primary check answers 402: the
#      application did not take the licence;
#   4. print the status of the licence manager, and run the hook after_start with the
#      generated inputs, such as the password of a first administrator.
#
# Systems Manager keeps the first 24,000 characters of the output. The output of apt and
# dpkg goes to the log of the step on the host; a failure prints its last lines. Nothing
# prints the database password or an input, and no input goes into the log.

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
pack="" version="" data_path="" port="" ping_path="" primary_path="" region=""
password_variable="" password_parameter="" hook_after_start=""
units=() packages=() runtimes=() files=() install_env=() inputs=()

# The state of the step. hook_env holds NAME=VALUE of each generated input for the hook, and
# licence_key the licence key of the step licence, so that no output shows it.
state="" log="" env_file="" installed=0 licence_key=""
hook_env=()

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
    primary) primary_path=$a ;;
    region) region=$a ;;
    unit) units+=("$a") ;;
    password) password_variable=$a password_parameter=$b ;;
    install_env) read_install_env "$a" "$b" ;;
    input) read_input "$a" "$b" "$c" ;;
    package) packages+=("$a $b $c $d") ;;
    runtime) runtimes+=("$a $b $c $d") ;;
    file) files+=("$a $b $c") ;;
    after_start) hook_after_start=$a ;;
    *) fail "the plan $plan has a line of the kind $kind, which this script does not read" ;;
    esac
  done <"$plan"
  if [[ -z $pack || -z $version || -z $data_path || -z $port || -z $ping_path ||
    -z $primary_path || -z $region || ${#units[@]} -eq 0 || ${#packages[@]} -eq 0 ]]; then
    fail "the plan $plan has no pack, version, data path, port, check, region, unit or package"
  fi
}

# read_install_env keeps a variable of the install of the packages. The loader of the core
# allows only the names and values of its list; this keeps a line of the plan whole.
read_install_env() {
  if [[ ! $1 =~ ^[A-Z][A-Z0-9_]{0,63}$ || ! $2 =~ ^[A-Za-z0-9._-]{1,64}$ ]]; then
    fail "the plan $plan has an install variable that is not NAME VALUE"
  fi
  install_env+=("$1=$2")
}

# read_input keeps an input of the pack: its kind, its key and its parameter.
read_input() {
  if [[ ! $1 =~ ^(text|file|generated)$ || ! $2 =~ ^[a-z][a-z0-9-]{0,62}$ ||
    $3 != /clanker-host/*/inputs/"$2" ]]; then
    fail "the plan $plan has an input that is not KIND KEY PARAMETER"
  fi
  inputs+=("$1 $2 $3")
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

# parameter_value writes the value of the answer of GetParameter into a file of mode 0600,
# or, with a variable name, as VARIABLE=VALUE. It prints the error of Systems Manager, never
# the value, and ends with 3 when the parameter does not exist.
read -r -d '' parameter_value <<'PY' || true
import json, os, re, sys
name, path, variable = sys.argv[1], sys.argv[2], sys.argv[3]
try:
    answer = json.load(sys.stdin)
except ValueError:
    sys.exit("clanker: the answer of Systems Manager for %s is not JSON" % name)
if "Parameter" not in answer:
    kind = answer.get("__type", "")
    if kind.split("#")[-1] == "ParameterNotFound":
        sys.exit(3)
    sys.exit("clanker: Systems Manager refused the read of %s: %s %s"
             % (name, kind, answer.get("message", answer.get("Message", ""))))
value = answer["Parameter"]["Value"]
if variable:
    if not re.fullmatch(r"[A-Za-z0-9._~+/=-]{8,512}", value):
        sys.exit("clanker: %s has a character that an environment file cannot hold" % name)
    value = "%s=%s\n" % (variable, value)
fd = os.open(path + ".new", os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
with os.fdopen(fd, "w") as out:
    out.write(value)
os.replace(path + ".new", path)
PY

# read_parameter reads the parameter NAME of the host with the credentials of the instance,
# signed by curl, and writes its value into the file PATH of mode 0600, or as VARIABLE=VALUE
# with a third argument. The host has no AWS CLI. It ends with 3 when the parameter does not
# exist.
read_parameter() {
  local name=$1 path=$2 variable=${3:-} token role body
  token=$(curl -fsS --max-time 5 -X PUT -H 'X-aws-ec2-metadata-token-ttl-seconds: 300' \
    "$imds/latest/api/token")
  role=$(metadata "$token" /latest/meta-data/iam/security-credentials/)
  body=$(printf '{"Name":"%s","WithDecryption":true}' "$name")
  metadata "$token" "/latest/meta-data/iam/security-credentials/$role" |
    python3 -I -c "$credentials_config" |
    curl -sS --max-time 20 -K - --aws-sigv4 "aws:amz:$region:ssm" \
      -H 'Content-Type: application/x-amz-json-1.1' \
      -H 'X-Amz-Target: AmazonSSM.GetParameter' \
      --data-binary "$body" "https://ssm.$region.amazonaws.com/" |
    python3 -I -c "$parameter_value" "$name" "$path" "$variable"
}

# write_password reads the database password from the parameter of the host, and writes the
# environment file of the units.
write_password() {
  mkdir -p "$(dirname "$env_file")"
  chmod 0700 "$(dirname "$env_file")"
  if [[ -z $password_variable ]]; then
    : >"$env_file"
    chmod 0600 "$env_file"
    return
  fi
  read_parameter "$password_parameter" "$env_file" "$password_variable" ||
    fail "the database password $password_parameter could not be read"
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
# The install variables of the pack reach the scripts of the package through apt and dpkg.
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
  say "Install the $what $name: the package $package${install_env[*]:+ with ${install_env[*]}}"
  DEBIAN_FRONTEND=noninteractive quietly env "${install_env[@]}" "${apt[@]}" install "$file"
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

# run_hook runs the hook after_start of the pack as root, with FIRST_START=1 the first time,
# and with the generated inputs of the step licence. A builtin exports them, so that no
# command line holds a value.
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
  if ! (
    if ((${#hook_env[@]} > 0)); then export "${hook_env[@]}"; fi
    FIRST_START=$first "$hook"
  ); then
    fail "the hook after_start of $pack failed"
  fi
  : >"$state/started"
}

# licence_manager prints the licence manager of the application, bin/license-manager of a
# package of the release that this step installed, or fails when it has none.
licence_manager() {
  local arch entry name item_arch url sum package manager
  arch=$(dpkg --print-architecture)
  for entry in "${packages[@]}"; do
    read -r name item_arch url sum <<<"$entry"
    if [[ $item_arch != "$arch" ]] || ! package=$(installed_package "$sum"); then
      continue
    fi
    manager=$(dpkg -L "$package" | grep -m 1 '/bin/license-manager$' || true)
    if [[ -n $manager && -x $manager ]]; then
      printf '%s' "$manager"
      return 0
    fi
  done
  return 1
}

# hide_keys prints its input with only the name of a line whose name has "key", without a
# line that holds the licence key of the step, at most 40 lines of 200 characters. The key
# reaches awk in its environment, not on its command line.
hide_keys() {
  sed -E 's/^([^:=]*[Kk][Ee][Yy][^:=]*[:=]).*/\1 (not shown)/' |
    LICENCE_KEY=$licence_key awk 'ENVIRON["LICENCE_KEY"] == "" ||
      index($0, ENVIRON["LICENCE_KEY"]) == 0' |
    cut -c 1-200 | head -n 40
}

# print_licence_status prints the status of the licence manager of the application between
# two marks, which the core reads into the state of the licence of the pack (docs/PACKS.md
# E.12). An application without a licence manager prints nothing.
print_licence_status() {
  local manager text
  manager=$(licence_manager) || return 0
  text=$("$manager" status 2>&1) || true
  printf -- '--- licence status of %s\n' "$pack"
  printf '%s\n' "$text" | hide_keys
  printf -- '--- end of the licence status of %s\n' "$pack"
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
  print_licence_status
  run_hook
  say "The step install of $pack $version ended"
}

# read_inputs reads the inputs of the pack from their parameters into the directory of the
# step, of mode 0700, and prints the kind and the key of each input that it read. An input
# that a person did not give has no parameter.
read_inputs() {
  local entry kind key parameter status
  mkdir -p "$state/inputs"
  chmod 0700 "$state/inputs"
  for entry in "${inputs[@]}"; do
    read -r kind key parameter <<<"$entry"
    status=0
    read_parameter "$parameter" "$state/inputs/$key" || status=$?
    case $status in
    0) printf '%s %s\n' "$kind" "$key" ;;
    3) rm -f "$state/inputs/$key" ;;
    *) fail "the input $key of $pack could not be read from $parameter" ;;
    esac
  done
}

# write_licence_file puts the licence file of the inputs into the data directory as
# <pack>.lic, owned by root with mode 0600, in one rename. Without a licence file it removes
# that file, so that an earlier file does not win over a new key.
write_licence_file() {
  local key=$1 target=$data_path/$pack.lic temporary
  if [[ -z $key ]]; then
    rm -f "$target"
    return
  fi
  temporary=$(mktemp "$data_path/.$pack.lic.XXXXXX")
  chown root:root "$temporary"
  chmod 0600 "$temporary"
  cat "$state/inputs/$key" >"$temporary"
  mv -f "$temporary" "$target"
  say "Wrote the licence file $target"
}

# activate_key activates the licence key of the inputs with the licence manager of the
# application. The units are stopped, so no content of the application sees the key on the
# command line of the licence manager, and no output shows it.
activate_key() {
  local key=$1 manager text
  if [[ -z $key ]]; then
    return
  fi
  licence_key=$(<"$state/inputs/$key")
  if [[ ! $licence_key =~ ^[A-Za-z0-9][A-Za-z0-9-]{7,127}$ ]]; then
    fail "the licence key of $pack is not 8 to 128 letters, digits and dashes"
  fi
  manager=$(licence_manager) ||
    fail "the application of $pack has no licence manager to activate a licence key"
  say "Activate the licence key with $manager"
  if ! text=$("$manager" activate "$licence_key" 2>&1); then
    printf '%s\n' "$text" | hide_keys >&2
    systemctl start "${units[@]}"
    fail "the licence manager did not activate the licence key of $pack; ${units[*]} run" \
      "as before"
  fi
  printf '%s\n' "$text" | hide_keys
}

# check_licence waits until the primary check of the pack answers on the loopback address,
# and fails when it answers 402 Payment Required: the application did not take the licence.
check_licence() {
  local url=http://127.0.0.1:$port$primary_path code="" waited=0
  until code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 "$url") &&
    [[ $code == 200 || $code == 402 ]]; do
    if ((waited >= ready_seconds)); then
      fail "$url answered ${code:-nothing}, not 200 or 402, for $ready_seconds s"
    fi
    sleep 5
    waited=$((waited + 5))
  done
  if [[ $code == 402 ]]; then
    print_licence_status
    fail "$url answers 402: the application did not take the licence of $pack"
  fi
  say "$url answers 200 with the licence"
}

# take_inputs sorts the inputs that read_inputs read: the key of the licence file, the key
# of the licence key, and the generated inputs for the hook. It removes the files of the
# inputs that it holds in variables.
take_inputs() {
  local given=$1 kind key
  while read -r kind key; do
    case $kind in
    file) file_key=$key ;;
    text) text_key=$key ;;
    generated)
      hook_env+=("CLANKER_INPUT_$(tr 'a-z-' 'A-Z_' <<<"$key")=$(<"$state/inputs/$key")")
      rm -f "$state/inputs/$key"
      ;;
    esac
  done <<<"$given"
}

licence_step() {
  local given file_key="" text_key=""
  wait_for_boot
  mount_data
  check_versions
  given=$(read_inputs)
  take_inputs "$given"
  say "Stop ${units[*]}"
  systemctl stop "${units[@]}"
  write_licence_file "$file_key"
  if [[ -z $file_key ]]; then
    activate_key "$text_key"
  fi
  rm -f "$state"/inputs/*
  rmdir "$state/inputs"
  say "Start ${units[*]}"
  systemctl start "${units[@]}"
  wait_ready
  if [[ -n $file_key || -n $text_key ]]; then
    check_licence
  fi
  print_licence_status
  run_hook
  say "The step licence of $pack ended"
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
  licence) licence_step ;;
  *) fail "the step $step is not built" ;;
  esac
}

main
