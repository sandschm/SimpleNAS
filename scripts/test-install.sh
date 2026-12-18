#!/usr/bin/env bash
# Tests parts of install.sh without root and without touching the host
# (Linux and macOS): what happens when the script ends unexpectedly, the
# choices on Docker, ZFS, Wi-Fi, Bluetooth and services that later runs
# remember, and the checks of the Go version and of the binary in build/.
# Part of `make test`.
set -uo pipefail
REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
FAILED=0
CASE=""

fail() { echo "FAIL  $CASE: $*"; FAILED=1; }
block() { # block NAME: the lines of install.sh between the BEGIN and END markers
  local b
  b="$(sed -n "/^# BEGIN $1/,/^# END $1/p" "$REPO/install.sh")"
  [[ "$b" == *"# END $1" ]] || { echo "block '$1' not found in install.sh" >&2; return 1; }
  printf '%s\n' "$b"
}
block abort >"$TMP/abort.sh" || exit 1
block choices >"$TMP/choices.sh" || exit 1
block "build checks" >"$TMP/build.sh" || exit 1

# ------------------------------------------------------------------ aborts
# The variables install.sh sets before the block, and a rollback that only
# leaves a trace.
cat >"$TMP/head.sh" <<'HEAD'
set -euo pipefail
LOG="$DIR/log"; STATUS_FILE="$DIR/status.json"; STATUS_STARTED=""
OLD_VERSION=v1; NEW_VERSION=v2; MODE=update
BINARY_SWAPPED=0; IN_ROLLBACK=0; EXPECTED_EXIT=0; CURRENT_STEP=""; ABORT_AT=""
GEN_PW=0; ADMIN_PW_SET=0; ADMIN_PASSWORD=""
do_rollback() { echo rollback >>"$DIR/events"; step "Rolling back"; info "restoring"; echo finished >>"$DIR/events"; }
HEAD
FINAL_FAILED='"phase":"failed","ok":false'

# run_case NAME EXIT ROLLBACKS STATUS [OUTPUT]: runs the script on stdin like a
# part of install.sh. STATUS and OUTPUT are parts of the expected text; "-"
# means that no status was written.
run_case() {
  CASE="$1"
  local dir="$TMP/case" out rc status n
  rm -rf "$dir"; mkdir -p "$dir"; : >"$dir/events"
  { cat "$TMP/head.sh" "$TMP/abort.sh"; echo arm_traps; echo 'step "Some step"'; cat; } >"$dir/run.sh"
  out="$(DIR="$dir" bash "$dir/run.sh" 2>&1)"; rc=$?
  status="$(cat "$dir/status.json" 2>/dev/null)"
  n="$(grep -c rollback "$dir/events")"
  [[ $rc -eq $2 ]] || fail "exit code $rc, want $2"
  [[ $n -eq $3 ]] || fail "$n rollbacks, want $3"
  if [[ "$4" == - ]]; then [[ -z "$status" ]] || fail "unexpected status: $status"
  else [[ "$status" == *"$4"* ]] || fail "status '$status' lacks '$4'"; fi
  [[ -z "${5:-}" || "$out" == *"$5"* ]] || fail "output lacks '$5': $out"
  [[ "$out" != *NOT-REACHED* ]] || fail "went on after the failure"
  if [[ $3 -eq 1 && "$4" == "$FINAL_FAILED" ]]; then
    [[ "$status" == *"rolled back to v1"* ]] || fail "status does not mention the rollback: $status"
    grep -qx finished "$dir/events" || fail "the rollback did not finish"
  fi
}

run_case "failure after the swap" 1 1 "$FINAL_FAILED" 'stopped unexpectedly in "Some step"' <<'SH'
write_status host "Applying the host configuration"
BINARY_SWAPPED=1
false
echo NOT-REACHED
SH
run_case "message names the command" 1 1 'false, exit 1' <<'SH'
BINARY_SWAPPED=1
false
SH
run_case "pipeline in an assignment" 1 1 "$FINAL_FAILED" "/does/not/exist" <<'SH'
BINARY_SWAPPED=1
x="$(cat /does/not/exist 2>/dev/null | cat)"
echo NOT-REACHED
SH
run_case "failure inside a function" 1 1 "$FINAL_FAILED" "cat /does/not/exist" <<'SH'
helper() { cat /does/not/exist; true; }
BINARY_SWAPPED=1
helper
echo NOT-REACHED
SH
run_case "unset variable" 1 1 "$FINAL_FAILED" "stopped unexpectedly" <<'SH'
BINARY_SWAPPED=1
echo "$no_such_variable"
echo NOT-REACHED
SH
run_case "bare exit 0 in the middle" 1 1 "$FINAL_FAILED" <<'SH'
BINARY_SWAPPED=1
exit 0
SH
run_case "failure before the swap" 1 0 "$FINAL_FAILED" <<'SH'
false
SH
run_case "die after the swap" 1 1 '"message":"no luck; rolled back to v1"' "error: no luck" <<'SH'
BINARY_SWAPPED=1
die "no luck"
echo NOT-REACHED
SH
run_case "failure during --rollback" 1 0 "$FINAL_FAILED" <<'SH'
BINARY_SWAPPED=1; IN_ROLLBACK=1
false
SH
run_case "rollback that fails itself" 1 1 '"phase":"failed","ok":false,"message":"no unit file"' <<'SH'
do_rollback() { echo rollback >>"$DIR/events"; false; die "no unit file"; }
BINARY_SWAPPED=1
false
SH
for sig in HUP INT TERM; do
  run_case "SIG$sig" 1 1 "$FINAL_FAILED" "interrupted by SIG$sig" <<SH
BINARY_SWAPPED=1
kill -$sig \$\$
sleep 1
echo NOT-REACHED
SH
done
run_case "second signal during the rollback" 1 1 "$FINAL_FAILED" <<'SH'
do_rollback() { echo rollback >>"$DIR/events"; kill -TERM $$; kill -HUP $$; echo finished >>"$DIR/events"; }
BINARY_SWAPPED=1
kill -TERM $$
sleep 1
SH
run_case "upgrade required" 3 0 '"phase":"upgrade_required"' <<'SH'
write_status upgrade_required "Breaking migrations pending" false
leave 3
SH
run_case "question declined" 1 0 - <<'SH'
leave 1
SH
run_case "normal end" 0 0 '"phase":"done","ok":true' <<'SH'
BINARY_SWAPPED=1
write_status "done" "Updated" true
leave 0
SH
run_case "handled failures" 0 0 - <<'SH'
BINARY_SWAPPED=1
set +e; false; rc=$?; set -e
helper() { false || return 1; }
helper || true
if helper; then echo NOT-REACHED; fi
[[ $rc -eq 0 ]] && echo NOT-REACHED
x="$(false || true)"
(exit 4) || true
leave 0
SH
run_case "generated password is shown" 1 0 "$FINAL_FAILED" "SeCrEt" <<'SH'
GEN_PW=1; ADMIN_PASSWORD=SeCrEt; ADMIN_PW_SET=1
false
SH

CASE="secrets"
grep -q SeCrEt "$TMP/case/log" "$TMP/case/status.json" && fail "the password is in the log or the status file"

CASE="terminal gone"
dir="$TMP/case"; rm -rf "$dir"; mkdir -p "$dir"; : >"$dir/events"
{ cat "$TMP/head.sh" "$TMP/abort.sh"; cat <<'SH'; } >"$dir/run.sh"
arm_traps
BINARY_SWAPPED=1
sleep 1
for i in 1 2 3 4 5 6 7 8 9; do echo "line $i"; done
leave 0
SH
DIR="$dir" bash "$dir/run.sh" 2>/dev/null | true
[[ "$(cat "$dir/events")" == $'rollback\nfinished' ]] || fail "rollback incomplete: $(cat "$dir/events")"
grep -q "$FINAL_FAILED" "$dir/status.json" 2>/dev/null || fail "no final status"

# ------------------------------------------------------------------ remembered choices
# shellcheck source=/dev/null
. "$TMP/choices.sh"
PACKAGES=""          # installed packages of the pretended host
dpkg-query() {
  local p; for p in "$@"; do :; done
  if [[ " $PACKAGES " == *" $p "* ]]; then printf installed
  elif [[ " $PACKAGES " == *" $p:removed "* ]]; then printf config-files
  else return 1; fi
}
# new_host NAME OS: a host on which nothing is installed yet.
# shellcheck disable=SC2034
new_host() {
  HOST="$1"; OS="$2"; PACKAGES=""
  CONF_DIR="$TMP/host"; rm -rf "$CONF_DIR"; mkdir -p "$CONF_DIR"
  OPTIONS_FILE="$CONF_DIR/install-options"
  BOOT_CONFIGS=("$CONF_DIR/boot/firmware/config.txt" "$CONF_DIR/boot/config.txt")
  mkdir -p "$CONF_DIR/boot/firmware"; echo "[all]" >"${BOOT_CONFIGS[0]}"
}
# run_choices MODE WANT [OPTION...]: one installer run. WANT lists what it would
# do, in this order: docker zfs services wifi-off bluetooth-off.
# shellcheck disable=SC2034
run_choices() {
  local want="$2" got="" o
  MODE="$1"; shift 2
  CASE="choices: $HOST, $MODE $*"
  DOCKER_OPT=""; ZFS_OPT=""; SERVICES_OFF_OPT=""; WIFI_OFF_OPT=""; BLUETOOTH_OFF_OPT=""; WIFI_IN_USE=0
  for o in "$@"; do case "$o" in
    --no-docker) DOCKER_OPT=no;; --with-docker) DOCKER_OPT=yes;;
    --no-zfs) ZFS_OPT=no;; --with-zfs) ZFS_OPT=yes;;
    --no-disable-services) SERVICES_OFF_OPT=no;; --disable-services) SERVICES_OFF_OPT=yes;;
    --keep-wifi) WIFI_OFF_OPT=no;; --keep-bluetooth) BLUETOOTH_OFF_OPT=no;;
    over-wifi) WIFI_IN_USE=1;;
  esac; done
  make_choices
  [[ $WIFI_IN_USE -eq 0 ]] || KEEP_WIFI=1
  record_choices
  [[ $NO_DOCKER -eq 1 ]] || got="$got docker"
  [[ $WITH_ZFS -eq 0 ]] || got="$got zfs"
  if [[ $DISABLE_SERVICES -eq 1 && ( $MODE == fresh || $MODE == repair ) ]]; then
    got="$got services"
    [[ $KEEP_WIFI -eq 1 ]] || got="$got wifi-off"
    [[ $KEEP_BT -eq 1 ]] || got="$got bluetooth-off"
  fi
  [[ "${got# }" == "$want" ]] || fail "does '${got# }', want '$want'"
  # The options of install.sh itself must set the variables used here.
  for o in "$@"; do [[ "$o" == over-wifi ]] || grep -qE "^    $o\) [A-Z_]+_OPT=(yes|no); shift;;$" "$REPO/install.sh" || fail "install.sh does not know $o"; done
}
ALL="docker zfs services wifi-off bluetooth-off"

new_host "Ubuntu, defaults" ubuntu
run_choices fresh "$ALL"
run_choices update "docker zfs"
run_choices repair "$ALL"

new_host "Ubuntu, everything left out" ubuntu
run_choices fresh "" --no-docker --no-zfs --no-disable-services
PACKAGES="docker.io zfsutils-linux"     # installed by the user for other purposes
run_choices update ""
run_choices upgrade ""
run_choices repair ""
run_choices fresh ""                    # reinstallation on the kept configuration
[[ "$(left_out)" == "Docker (--with-docker), ZFS tools (--with-zfs), system services, Wi-Fi and Bluetooth (--disable-services)" ]] || fail "left_out: $(left_out)"
run_choices repair "docker" --with-docker
run_choices update "docker zfs" --with-zfs
run_choices repair "docker zfs services bluetooth-off" --disable-services --keep-wifi
run_choices repair "docker zfs services bluetooth-off"
[[ "$(left_out)" == "Wi-Fi" ]] || fail "left_out: $(left_out)"
run_choices repair "$ALL" --disable-services
run_choices repair "$ALL"
[[ "$(left_out)" == "" ]] || fail "left_out: $(left_out)"
[[ "$(grep -c = "$OPTIONS_FILE")" -eq 5 && "$(head -n1 "$OPTIONS_FILE")" == "#"* ]] || fail "record: $(cat "$OPTIONS_FILE")"
[[ ! -e "$OPTIONS_FILE.tmp" ]] || fail "temporary file left"

new_host "radios kept" ubuntu
run_choices fresh "docker zfs services" --keep-wifi --keep-bluetooth
run_choices repair "docker zfs services"

new_host "installed over Wi-Fi" ubuntu
run_choices fresh "docker zfs services bluetooth-off" over-wifi
run_choices repair "docker zfs services bluetooth-off"   # by cable now; nobody asked to switch Wi-Fi off

new_host "Debian" debian
run_choices fresh "$(echo "$ALL" | sed 's/ zfs//')"
run_choices update "docker"
new_host "Debian with ZFS" debian
run_choices fresh "$ALL" --with-zfs
run_choices update "docker"             # no DKMS build with every update
run_choices repair "$ALL" --with-zfs

# Installations of v0.3.3 and older have no record.
new_host "old, defaults" ubuntu
PACKAGES="docker.io zfsutils-linux"; printf 'bluetooth\nwpa_supplicant\n' >"$CONF_DIR/disabled-services"
printf '# SimpleNAS: Wi-Fi disabled (remove to re-enable)\ndtoverlay=disable-wifi\ndtoverlay=disable-bt\n' >>"${BOOT_CONFIGS[0]}"
run_choices update "docker zfs"
[[ ! -e "$OPTIONS_FILE" ]] || fail "guesses must not be recorded"
run_choices repair "$ALL"
new_host "old, everything left out" ubuntu
PACKAGES="docker.io:removed"
run_choices update ""
run_choices repair ""
new_host "old, radios kept" ubuntu
PACKAGES="docker.io"; echo ModemManager >"$CONF_DIR/disabled-services"
run_choices repair "docker services"
run_choices update "docker" --no-docker --with-docker
run_choices repair "docker services"    # one recorded choice says nothing about the others
new_host "old, without config.txt" ubuntu
rm "${BOOT_CONFIGS[0]}"; PACKAGES="docker.io"; echo wpa_supplicant >"$CONF_DIR/disabled-services"
run_choices repair "docker services wifi-off"

# ------------------------------------------------------------------ Go version
# shellcheck source=/dev/null
. "$TMP/build.sh"
SCRIPT_DIR="$TMP/src"; mkdir -p "$SCRIPT_DIR"
have() { [[ -n "$GO_VERSION" ]]; }
go() { echo "go version $GO_VERSION linux/arm64"; }
go_case() { # go_case GO.MOD-VERSION INSTALLED yes|no
  CASE="go $2 for go.mod $1"; GO_VERSION="$2"
  printf 'module simplenas\n\ngo %s\n' "$1" >"$SCRIPT_DIR/go.mod"
  local got=no; go_is_enough && got=yes
  [[ $got == "$3" ]] || fail "enough: $got, want $3"
}
go_case 1.25 "" no
go_case 1.25 go1.22.2 no
go_case 1.25 go1.24.9 no
go_case 1.25 go1.25.0 yes
go_case 1.25 go1.26.1 yes
go_case 1.25.3 go1.27rc1 yes
go_case 1.25 "devel go1.28-abcdef0" yes
go_case 1.25 go2.0 yes
go_case 1.25 nonsense no
CASE="go.mod of the repository"
unset -f go
SCRIPT_DIR="$REPO"; go() { echo "go version go99.0 linux/arm64"; }
go_is_enough || fail "its version could not be read"

# ------------------------------------------------------------------ binary in build/
binary_version() { echo "$BUILT"; }
git() { [[ -n "$SOURCES" ]] || return 128; echo "$SOURCES"; }
# shellcheck disable=SC2034
stale_case() { # stale_case NAME BINARY-PATH BUILT SOURCES WANT
  CASE="build: $1"; NEW_BIN="$2"; BUILT="$3"; SOURCES="$4"
  local got; got="$(stale_build)"
  [[ "$got" == "$5" ]] || fail "stale_build says '$got', want '$5'"
}
B="$SCRIPT_DIR/build/simplenas-linux-arm64"
stale_case "current" "$B" v0.3.3-2-gabc-dirty v0.3.3-2-gabc-dirty ""
stale_case "left from the last release" "$B" v0.3.3 v0.3.3-2-gabc-dirty v0.3.3-2-gabc-dirty
stale_case "no git" "$B" v0.3.3 "" ""
stale_case "release archive" "$SCRIPT_DIR/simplenas" v0.3.3 v0.3.4 ""
stale_case "built from source" "" "" v0.3.4 ""

[[ $FAILED -eq 0 ]] && echo "install.sh aborts, choices, build checks: ok"
exit $FAILED
