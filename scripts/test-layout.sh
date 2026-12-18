#!/usr/bin/env bash
# Tests the part of install.sh that moves installations of v0.3.3 and older
# below /opt/simplenas, against a temporary root (no root needed, runs on
# Linux and macOS). Part of `make test`.
set -uo pipefail
REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
FAILED=0
CASE=""

block="$(sed -n '/^# BEGIN layout/,/^# END layout/p' "$REPO/install.sh")"
[[ "$block" == *"adopt_old_layout()"*"# END layout" ]] || { echo "layout block not found in install.sh" >&2; exit 1; }
eval "$block"

check() { # check DESCRIPTION COMMAND...
  local what="$1"; shift
  if ! "$@"; then echo "FAIL  $CASE: $what"; FAILED=1; fi
}
holds() { [[ "$(cat "$1" 2>/dev/null)" == "$2" ]]; }
links_to() { [[ -L "$1" && "$(readlink "$1")" == "$2" ]]; }
missing() { [[ ! -e "$1" && ! -L "$1" ]]; }
put() { mkdir -p "$(dirname "$1")"; printf '%s\n' "$2" >"$1"; chmod 755 "$1"; }

# new_root NAME: the path variables of install.sh below a fresh directory.
# shellcheck disable=SC2034
new_root() {
  CASE="$1"; R="$TMP/$1"; mkdir -p "$R"
  PREFIX="$R/opt/simplenas"; BIN="$PREFIX/bin/simplenas"; PLUGIN_DIR="$PREFIX/plugins"; SHARE_DIR="$PREFIX"
  BIN_LINK="$R/usr/local/bin/simplenas"
  OLD_PLUGIN_DIR="$R/usr/lib/simplenas/plugins"; OLD_SHARE_DIR="$R/usr/local/share/simplenas"
  UPDATE_DIR="$R/var/lib/simplenas/update"; SCRIPT_DIR="$R/archive"
}
old_install() { # what v0.3.3 leaves on a host
  put "$BIN_LINK" v0.3.3; put "$BIN_LINK.prev" v0.3.2
  put "$OLD_PLUGIN_DIR/clamav/bin/simplenas-plugin-clamav" clamav
  put "$OLD_PLUGIN_DIR/.downloads/x" x
  put "$OLD_SHARE_DIR/install.sh" old; put "$UPDATE_DIR/current/install.sh" old
}
adopted() { # the state after every successful move
  check "binary moved" holds "$BIN" v0.3.3
  check "command is a link" links_to "$BIN_LINK" "$BIN"
  check "command runs the binary" holds "$BIN_LINK" v0.3.3
  check "old plugin path is a link" links_to "$OLD_PLUGIN_DIR" "$PLUGIN_DIR"
  check "no leftovers next to the command" missing "$BIN_LINK.prev"
  check "no temporary plugin copy" missing "$PLUGIN_DIR.new"
  check "old plugin directory gone" missing "$OLD_PLUGIN_DIR.moved"
  check "old script copies gone" missing "$OLD_SHARE_DIR"
  check "stale rollback script gone" missing "$UPDATE_DIR/current"
  check "no longer the old layout" eval '! has_old_layout'
}

new_root fresh
check "nothing to adopt" adopt_old_layout
check "nothing created" missing "$PREFIX"
put "$BIN" new
check "link" link_binary
check "command is a link" links_to "$BIN_LINK" "$BIN"
check "link again" link_binary
check "binary untouched" holds "$BIN" new

new_root update
old_install
check "old layout seen" has_old_layout
check "adopt" adopt_old_layout
adopted
check "previous binary moved" holds "$BIN.prev" v0.3.2
check "plugin moved" holds "$PLUGIN_DIR/clamav/bin/simplenas-plugin-clamav" clamav
check "plugin executable" test -x "$PLUGIN_DIR/clamav/bin/simplenas-plugin-clamav"
check "hidden files moved" holds "$PLUGIN_DIR/.downloads/x" x
check "second run" adopt_old_layout
adopted
check "previous binary still there" holds "$BIN.prev" v0.3.2

new_root no-plugins
put "$BIN_LINK" v0.3.3
check "adopt" adopt_old_layout
adopted
check "no previous binary" missing "$BIN.prev"
check "old version can install plugins" mkdir "$OLD_PLUGIN_DIR/new"
check "they land below the prefix" test -d "$PLUGIN_DIR/new"

new_root interrupted
old_install
(
  link_binary() { return 1; }
  adopt_old_layout
) && check "failure reported" false
check "still the old layout" has_old_layout
check "old command intact" holds "$BIN_LINK" v0.3.3
check "old plugin path works" holds "$OLD_PLUGIN_DIR/clamav/bin/simplenas-plugin-clamav" clamav
check "adopt again" adopt_old_layout
adopted
check "previous binary moved" holds "$BIN.prev" v0.3.2
check "plugin moved" holds "$PLUGIN_DIR/clamav/bin/simplenas-plugin-clamav" clamav

# v0.3.3's install.sh --update --force on a moved installation renames the
# link to .prev and puts a real file in its place.
new_root downgrade
put "$BIN" v0.4.0; put "$BIN.prev" v0.3.9; put "$PLUGIN_DIR/clamav/plugin.json" clamav
link_binary; mkdir -p "$(dirname "$OLD_PLUGIN_DIR")"; ln -s "$PLUGIN_DIR" "$OLD_PLUGIN_DIR"
mv "$BIN_LINK" "$BIN_LINK.prev"; put "$BIN_LINK" v0.3.3
check "adopt" adopt_old_layout
adopted
check "previous is the newer version" holds "$BIN.prev" v0.4.0
check "plugins kept" holds "$PLUGIN_DIR/clamav/plugin.json" clamav

# This install.sh with a binary of v0.3.3: the binary is in the new place, but
# it keeps its plugins in the old one.
new_root old-binary
put "$BIN" v0.3.3; link_binary; mkdir -p "$PLUGIN_DIR"
put "$OLD_PLUGIN_DIR/clamav/bin/simplenas-plugin-clamav" clamav
check "old plugins seen" has_old_plugins
check "adopt" adopt_old_layout
adopted
check "plugin moved" holds "$PLUGIN_DIR/clamav/bin/simplenas-plugin-clamav" clamav
check "done" eval '! has_old_plugins'

# The same, and plugins were installed again in the new place meanwhile.
new_root both-places
put "$BIN" v0.4.0; put "$BIN.prev" v0.3.3; link_binary
put "$PLUGIN_DIR/clamav/plugin.json" new
put "$OLD_PLUGIN_DIR/clamav/plugin.json" old; put "$OLD_PLUGIN_DIR/clamav/only-old" old
put "$OLD_PLUGIN_DIR/cloud-sync/plugin.json" cloud-sync
check "adopt" adopt_old_layout
check "the newer package wins" holds "$PLUGIN_DIR/clamav/plugin.json" new
check "packages are not mixed" missing "$PLUGIN_DIR/clamav/only-old"
check "the other one is moved" holds "$PLUGIN_DIR/cloud-sync/plugin.json" cloud-sync
check "old path is a link" links_to "$OLD_PLUGIN_DIR" "$PLUGIN_DIR"
check "binary untouched" holds "$BIN" v0.4.0
check "previous binary untouched" holds "$BIN.prev" v0.3.3

# Plugin packages moved to another disk by hand.
new_root linked-plugins
old_install
mkdir -p "$R/disk"; mv "$OLD_PLUGIN_DIR" "$R/disk/plugins"; ln -s "$R/disk/plugins" "$OLD_PLUGIN_DIR"
check "adopt" adopt_old_layout
adopted
check "plugin copied" holds "$PLUGIN_DIR/clamav/bin/simplenas-plugin-clamav" clamav
check "original kept" holds "$R/disk/plugins/clamav/bin/simplenas-plugin-clamav" clamav

[[ $FAILED -eq 0 ]] && echo "install.sh layout: ok"
exit $FAILED
