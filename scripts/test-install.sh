#!/usr/bin/env bash
# Tests parts of install.sh without root and without touching the host
# (Linux and macOS): what happens when the script ends unexpectedly.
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

[[ $FAILED -eq 0 ]] && echo "install.sh aborts: ok"
exit $FAILED
