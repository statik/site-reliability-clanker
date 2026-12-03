#!/usr/bin/env bash
# The part of scripts/verify/host-app-check.sh that runs inside the container.
#
#   in-container.sh setup      stand-ins, a data volume and the stub packages; it prints
#                              the architecture and the SHA-256 of each package
#   in-container.sh scenario   the steps install and licence of the deploy document in
#                              /check/commands, with the checks after each
set -euo pipefail

readonly check=/check volume=vol-0123456789abcdef0 data=/var/lib/ledger
readonly ssm=/srv/ssm/clanker-host/test-env/ledger
readonly deploy_log=/var/log/clanker-ledger-deploy.log
readonly file_secret=SECRET-LINE-OF-THE-LICENCE-FILE-7f3a
readonly key_secret=KEY-SECRET-0042-ABCD
readonly bad_key=BAD-KEY-SECRET-0099
readonly admin_password=generated-admin-password-0123456789
failures=0

pass() { printf 'PASS  %s\n' "$*"; }

failed() {
  printf 'FAIL  %s\n' "$*"
  failures=$((failures + 1))
}

# refuses succeeds when the command fails.
refuses() {
  ! "$@"
}

# expect reports whether a command succeeds.
expect() {
  local what=$1
  shift
  if "$@"; then pass "$what"; else failed "$what"; fi
}

# build_deb makes a Debian package from a directory tree.
build_deb() {
  local name=$1 version=$2 root=$3 out=$4
  mkdir -p "$root/DEBIAN"
  printf 'Package: %s\nVersion: %s\nArchitecture: %s\nMaintainer: check\n' \
    "$name" "$version" "$(dpkg --print-architecture)" >"$root/DEBIAN/control"
  printf 'Description: a stub of scripts/verify/host-app-check.sh\n' >>"$root/DEBIAN/control"
  dpkg-deb --root-owner-group --build "$root" "$out" >/dev/null
}

build_packages() {
  local arch work=/srv/build
  arch=$(dpkg --print-architecture)
  mkdir -p "$work/ledger/opt/ledger/bin" "$work/ledger/lib/systemd/system" \
    "$work/r/opt/R/4.6.2/bin" /srv/pool
  install -m 0755 "$check/stub/license-manager" "$work/ledger/opt/ledger/bin/license-manager"
  install -m 0644 "$check/stub/server.py" "$work/ledger/opt/ledger/bin/server.py"
  printf '[Unit]\nDescription=The stub application\n\n[Service]\n' \
    >"$work/ledger/lib/systemd/system/ledger.service"
  printf 'ExecStart=/usr/bin/python3 /opt/ledger/bin/server.py\n\n' \
    >>"$work/ledger/lib/systemd/system/ledger.service"
  printf '[Install]\nWantedBy=multi-user.target\n' >>"$work/ledger/lib/systemd/system/ledger.service"
  mkdir -p "$work/ledger/DEBIAN"
  # Like the postinst of the package of Connect 2026.11.1: it enables its unit, and only
  # without the variable it starts a trial and starts the unit.
  cat >"$work/ledger/DEBIAN/postinst" <<'POSTINST'
#!/bin/sh
set -e
systemctl daemon-reload
systemctl enable ledger.service
if [ -z "${RSTUDIO_INSTALL_NO_LICENSE_INITIALIZATION:-}" ]; then
  /opt/ledger/bin/license-manager initialize
  systemctl start ledger.service
fi
POSTINST
  chmod 0755 "$work/ledger/DEBIAN/postinst"
  build_deb ledger 4.2.1-1 "$work/ledger" "/srv/pool/ledger_4.2.1_$arch.deb"
  printf '#!/bin/sh\necho R 4.6.2\n' >"$work/r/opt/R/4.6.2/bin/R"
  chmod 0755 "$work/r/opt/R/4.6.2/bin/R"
  build_deb r-4.6.2 4.6.2-1 "$work/r" "/srv/pool/r-4.6.2_1_$arch.deb"
  printf 'arch %s\n' "$arch"
  printf 'ledger %s\n' "$(sha256sum "/srv/pool/ledger_4.2.1_$arch.deb" | cut -d ' ' -f 1)"
  printf 'r %s\n' "$(sha256sum "/srv/pool/r-4.6.2_1_$arch.deb" | cut -d ' ' -f 1)"
}

# make_certificates makes a certificate authority that the container trusts, and a server
# certificate for the names of Systems Manager and of the package server.
make_certificates() {
  local tls=/srv/tls
  mkdir -p "$tls"
  openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=check-ca \
    -keyout "$tls/ca.key" -out "$tls/ca.crt" 2>/dev/null
  openssl req -newkey rsa:2048 -nodes -subj /CN=ssm.us-east-1.amazonaws.com \
    -keyout "$tls/server.key" -out "$tls/server.csr" 2>/dev/null
  printf 'subjectAltName=DNS:ssm.us-east-1.amazonaws.com,DNS:packages.example.com\n' \
    >"$tls/san.ext"
  openssl x509 -req -in "$tls/server.csr" -CA "$tls/ca.crt" -CAkey "$tls/ca.key" \
    -CAcreateserial -days 1 -extfile "$tls/san.ext" -out "$tls/server.crt" 2>/dev/null
  cp "$tls/ca.crt" /usr/local/share/ca-certificates/check-ca.crt
  update-ca-certificates >/dev/null 2>&1
}

setup() {
  ip addr add 169.254.169.254/32 dev lo
  printf '127.0.0.1 ssm.us-east-1.amazonaws.com packages.example.com\n' >>/etc/hosts
  make_certificates
  mkdir -p "$ssm" /srv/pool
  printf 'fake-database-password-1' >"$ssm/database-password"
  systemd-run --quiet --unit=fake-aws python3 "$check/fake_aws.py" /srv/tls/server.crt \
    /srv/tls/server.key
  until curl -s -o /dev/null https://ssm.us-east-1.amazonaws.com/; do sleep 1; done
  truncate -s 64M /srv/volume.img
  mkdir -p /dev/disk/by-id
  ln -sf "$(losetup -f --show /srv/volume.img)" \
    "/dev/disk/by-id/nvme-Amazon_Elastic_Block_Store_${volume//-/}"
  build_packages
}

# run_step runs the commands of the document with sh, as Run Command runs them, with the
# step and the volume as its parameters. The output of the step is /check/out-NAME.
run_step() {
  local step=$1 name=$2
  sed -e "s/{{ step }}/$step/" -e "s/{{ volume }}/$volume/" "$check/commands" |
    sh >"$check/out-$name" 2>&1
}

# hidden reports whether neither the output of a step nor the log of the steps holds a text.
hidden() {
  ! grep -qF -- "$1" "$check/out-$2" "$deploy_log"
}

has() {
  grep -qF -- "$1" "$check/out-$2"
}

check_install() {
  expect "install: the step ended" run_step install install
  expect "install: the package got the install variable" \
    has "the package ledger with RSTUDIO_INSTALL_NO_LICENSE_INITIALIZATION=1" install
  expect "install: the package started no trial" test ! -e /var/lib/ledger-licence/trial-started
  expect "install: the status of the licence is in the output" \
    has "--- licence status of ledger" install
  expect "install: the status says that no licence is valid" has "Status: Expired" install
  expect "install: the first administrator waits for the licence" \
    has "waits for the step licence" install
  expect "install: the database password is in no output" hidden fake-database-password-1 install
  expect "install: the environment file has mode 0600" \
    test "$(stat -c %a /etc/clanker/ledger/environment)" = 600
}

check_licence_file() {
  printf 'valid-licence\n%s\n' "$file_secret" >"$ssm/inputs/license-file"
  printf '%s' "$admin_password" >"$ssm/inputs/admin-password"
  expect "file: the step licence ended" run_step licence file
  expect "file: the licence file is in the data directory, root, mode 0600" \
    test "$(stat -c '%U %G %a' "$data/ledger.lic")" = "root root 600"
  expect "file: the licence file is the file of the parameter" \
    cmp -s "$data/ledger.lic" "$ssm/inputs/license-file"
  expect "file: no copy of the file is left" \
    test -z "$(find "$data" /var/lib/clanker/ledger -name '*.lic.*' -o -name inputs)"
  expect "file: the file is in no output and no log" hidden "$file_secret" file
  expect "file: the status says that the licence is valid" has "Status: Activated" file
  expect "file: the hook made the first administrator" \
    has "Made the first administrator admin" file
  expect "file: the first administrator has the password of the core" \
    grep -q "$(printf '%s' "$admin_password" | sha256sum | cut -d ' ' -f 1)" "$data/users.json"
  expect "file: the password is in no output and no log" hidden "$admin_password" file
}

check_licence_key() {
  rm -f "$ssm/inputs/license-file"
  printf '%s' "$key_secret" >"$ssm/inputs/license-key"
  expect "key: the step licence ended" run_step licence key
  expect "key: the licence file is gone" test ! -e "$data/ledger.lic"
  expect "key: the licence manager has the key" \
    test "$(cat /var/lib/ledger-licence/key)" = "$key_secret"
  expect "key: the key is in no output and no log" hidden "$key_secret" key
  expect "key: the status hides the line of the key" has "License-Key: (not shown)" key
  expect "key: the hook kept the first user" has "Connect has a first user" key
}

check_refusals() {
  printf '%s' "$bad_key" >"$ssm/inputs/license-key"
  expect "bad key: the step licence fails" refuses run_step licence bad-key
  expect "bad key: the output says why" has "did not activate the licence key" bad-key
  expect "bad key: the key is in no output and no log" hidden "$bad_key" bad-key
  expect "bad key: the application runs as before" systemctl is-active --quiet ledger.service
  rm -f "$ssm/inputs/license-key" /var/lib/ledger-licence/key
  printf 'not a licence\n%s\n' "$file_secret" >"$ssm/inputs/license-file"
  expect "bad file: the step licence fails" refuses run_step licence bad-file
  expect "bad file: the output says that the application answers 402" \
    has "answers 402: the application did not take the licence" bad-file
  expect "bad file: the file is in no output and no log" hidden "$file_secret" bad-file
  expect "an unknown step fails" refuses run_step restore unknown
  expect "the metadata address refuses another user" \
    refuses setpriv --reuid=65534 --regid=65534 --clear-groups \
    curl -s -m 3 -X PUT http://169.254.169.254/latest/api/token
  expect "the metadata address answers root" \
    curl -s -m 3 -X PUT -o /dev/null http://169.254.169.254/latest/api/token
}

scenario() {
  mkdir -p "$ssm/inputs"
  check_install
  check_licence_file
  check_licence_key
  check_refusals
  if ((failures > 0)); then
    printf '%d checks failed\n' "$failures"
    exit 1
  fi
  echo "RESULT: the steps install and licence passed every check"
}

case ${1:-} in
setup) setup ;;
scenario) scenario ;;
*)
  echo "usage: in-container.sh setup|scenario" >&2
  exit 2
  ;;
esac
