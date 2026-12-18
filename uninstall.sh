#!/usr/bin/env bash
# SimpleNAS uninstaller.
#   sudo ./uninstall.sh                 remove the service, binary and generated configs; keep LDAP data and packages
#   sudo ./uninstall.sh --purge         additionally remove the LDAP directory, SimpleNAS config and state
#   sudo ./uninstall.sh --purge --remove-packages   also remove the packages install.sh added (slapd, sssd, samba,
#                                       nfs, avahi, docker, ...); Docker is removed, not purged, so /var/lib/docker stays
#   --restore-services                  re-enable the system services install.sh disabled
#   --delete-homes                      with --purge: also delete the home directories of directory users
# Files on data disks are never deleted; home directories only with --delete-homes.
set -euo pipefail
PURGE=0; REMOVE_PKGS=0; RESTORE=0; YES=0; DELETE_HOMES=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    --purge) PURGE=1; shift;;
    --remove-packages) REMOVE_PKGS=1; shift;;
    --restore-services) RESTORE=1; shift;;
    --delete-homes) DELETE_HOMES=1; shift;;
    -y|--yes) YES=1; shift;;
    -h|--help) sed -n '2,9p' "$0"; exit 0;;
    *) echo "unknown option $1" >&2; exit 1;;
  esac
done
[[ $EUID -eq 0 ]] || { echo "run as root" >&2; exit 1; }
[[ $DELETE_HOMES -eq 1 && $PURGE -ne 1 ]] && { echo "--delete-homes requires --purge" >&2; exit 1; }
CONF_DIR=/etc/simplenas; STATE_DIR=/var/lib/simplenas
# Same paths as in install.sh. Up to v0.3.3 the binary itself was at BIN_LINK.
PREFIX=/opt/simplenas; BIN="$PREFIX/bin/simplenas"; BIN_LINK=/usr/local/bin/simplenas
if [[ -f "$BIN_LINK" && ! -L "$BIN_LINK" ]]; then BIN="$BIN_LINK"; fi
# install.sh never installs into a source checkout; do not delete one either.
PREFIX_IS_OURS=1
if [[ -e "$PREFIX/go.mod" || -e "$PREFIX/.git" ]]; then PREFIX_IS_OURS=0; fi
CONF="$CONF_DIR/config.yaml"
step() { echo; echo "==> $*"; }
unit_exists() { systemctl list-unit-files --no-legend "$1" 2>/dev/null | grep -q .; }
# restore FILE [MARKER]: put back the pre-SimpleNAS version if one was kept.
# A kept copy that is itself SimpleNAS output (older installers saved one) is
# dropped instead, so uninstalling never re-installs our own configuration.
restore() {
  local f="$1" marker="${2:-Managed by SimpleNAS}" orig="$1.simplenas-orig"
  [[ -f "$orig" ]] || return 1
  if grep -q "$marker" "$orig"; then rm -f "$orig"; return 1; fi
  mv -f "$orig" "$f" && echo "    restored $f"
}
conf_value() { grep -m1 -E "^\s*$1:" "$CONF" 2>/dev/null | sed -E "s/^\s*$1:\s*//; s/\s+\$//; s/\"//g" || true; }
BASE_DN="$(conf_value base_dn)"
HOME_BASE="$(conf_value home_base)"; [[ -n "$HOME_BASE" ]] || HOME_BASE=/srv/homes

# Packages --remove-packages takes: those install.sh recorded as new on this
# host, minus generic tools; without a record, the services SimpleNAS is built on.
KEEP_PKGS=" ca-certificates curl openssl jq rsync util-linux e2fsprogs parted gdisk acl attr libpam-modules mdadm "
PKG_LIST=()
if [[ -f "$CONF_DIR/installed-packages" ]]; then
  while read -r p; do [[ -n "$p" && "$KEEP_PKGS" != *" $p "* ]] && PKG_LIST+=("$p") || true; done <"$CONF_DIR/installed-packages"
else
  PKG_LIST=(slapd ldap-utils sssd sssd-ldap sssd-tools libnss-sss libpam-sss samba samba-common-bin samba-vfs-modules smbclient
    nfs-kernel-server cifs-utils avahi-daemon avahi-utils docker.io docker-compose-v2 docker-compose wsdd-server wsdd)
fi

# Home directories of directory users, read while the directory still exists.
LDAP_HOMES=""
if [[ $DELETE_HOMES -eq 1 && -n "$BASE_DN" ]] && command -v ldapsearch >/dev/null; then
  LDAP_HOMES="$(ldapsearch -Q -LLL -Y EXTERNAL -H ldapi:/// -b "ou=users,$BASE_DN" '(objectClass=posixAccount)' homeDirectory 2>/dev/null | awk '/^homeDirectory:/{print $2}' || true)"
fi

echo "SimpleNAS uninstall: purge=$PURGE remove-packages=$REMOVE_PKGS restore-services=$RESTORE delete-homes=$DELETE_HOMES"
if [[ $DELETE_HOMES -eq 1 ]]; then
  echo "Home directories of directory users WILL BE DELETED:"; echo "$LDAP_HOMES" | sed 's/^/    /'
else
  echo "User data in home directories and on data disks is kept."
fi
if [[ $YES -ne 1 ]]; then read -r -p "Continue? [y/N] " a; [[ "$a" =~ ^[Yy] ]] || exit 1; fi

step "Removing plugins"
# The daemon knows how to run the plugins' own uninstall hooks; after that
# (or when the binary is too old or broken) the host is cleaned by hand.
if [[ -x "$BIN" ]]; then
  if ! "$BIN" -config "$CONF" plugin uninstall --all --purge 2>&1 | sed 's/^/    /'; then
    echo "    ! 'simplenas plugin uninstall --all --purge' failed; removing plugin files and units by hand"
  fi
fi
# Units a plugin created through the core API carry a marker in [Unit].
for unit in /etc/systemd/system/*.service /etc/systemd/system/*.timer /etc/systemd/system/*.socket /etc/systemd/system/*.path /etc/systemd/system/*.mount; do
  [[ -f "$unit" ]] || continue
  grep -q '^X-SimpleNAS-Plugin=' "$unit" || continue
  name="$(basename "$unit")"
  systemctl disable --now "$name" 2>/dev/null || true
  rm -f "$unit"
  echo "    removed plugin unit $name"
done
rm -rf /usr/lib/simplenas /run/simplenas
[[ $PREFIX_IS_OURS -eq 0 ]] || rm -rf "$PREFIX/plugins"
if [[ $PURGE -eq 1 ]]; then
  rm -rf "$CONF_DIR/plugins" "$STATE_DIR/plugins"
  echo "    removed plugin packages, sockets, secrets and data"
else
  echo "    removed plugin packages and sockets (settings and data kept for a reinstall; --purge removes them)"
fi
systemctl daemon-reload

step "Stopping SimpleNAS"
# A transient update unit (install.sh --update started from the web UI) must not keep running.
systemctl stop simplenas-update.service 2>/dev/null || true
systemctl reset-failed simplenas-update.service 2>/dev/null || true
systemctl disable --now simplenas 2>/dev/null || true
rm -f /etc/systemd/system/simplenas.service "$BIN_LINK" "$BIN_LINK.prev" "$BIN_LINK.failed"
rm -rf /usr/local/share/simplenas
if [[ $PREFIX_IS_OURS -eq 1 ]]; then
  rm -f "$PREFIX/bin/simplenas" "$PREFIX/bin/simplenas.prev" "$PREFIX/bin/simplenas.failed" "$PREFIX/bin/simplenas.new"
  # install.sh keeps copies of the scripts for the web UI's rollback/uninstall buttons.
  rm -f "$PREFIX/install.sh" "$PREFIX/uninstall.sh" "$PREFIX/simplenas.service"
  rmdir "$PREFIX/bin" 2>/dev/null || true
  rmdir "$PREFIX" 2>/dev/null || { [[ ! -d "$PREFIX" ]] || echo "    $PREFIX kept: it holds files SimpleNAS did not install"; }
fi

# Accounts install.sh took over into the directory come back as local accounts,
# with the passwd/shadow lines (and so the passwords) from before the installation.
if [[ -s "$STATE_DIR/local-users/passwd" ]]; then
  step "Restoring the local accounts SimpleNAS had taken over"
  while IFS= read -r line; do
    n="${line%%:*}"; [[ -n "$n" ]] || continue
    if grep -q "^$n:" /etc/passwd; then echo "    $n is already a local account"; continue; fi
    echo "$line" >>/etc/passwd
    s="$(grep -m1 "^$n:" "$STATE_DIR/local-users/shadow" 2>/dev/null || true)"
    [[ -n "$s" ]] && ! grep -q "^$n:" /etc/shadow && echo "$s" >>/etc/shadow
    echo "    restored $n (password as before the installation)"
  done <"$STATE_DIR/local-users/passwd"
  command -v sss_cache >/dev/null && sss_cache -E 2>/dev/null || true
fi

step "Removing managed mounts"
# Let go of the disks first: stop exporting and serving them, then unmount.
command -v exportfs >/dev/null && exportfs -ua 2>/dev/null || true
systemctl stop smbd nmbd 2>/dev/null || true
BUSY=""
for unit in /etc/systemd/system/*.automount /etc/systemd/system/*.mount; do
  [[ -f "$unit" ]] || continue
  grep -q '^X-SimpleNAS-ID=' "$unit" || continue
  name="$(basename "$unit")"
  where="$(sed -n 's/^Where=//p' "$unit" | head -1)"
  systemctl disable --now "$name" 2>/dev/null || true
  rm -f "$unit"
  if [[ -n "$where" && "$name" == *.mount ]] && mountpoint -q "$where" 2>/dev/null; then
    BUSY="$BUSY $where"; echo "    removed $name, but $where is still mounted (busy)"
  else
    echo "    removed $name"
  fi
done
# Per-device drop-ins that shorten the boot wait for absent USB disks.
for f in /etc/systemd/system/*.device.d/simplenas.conf; do
  [[ -f "$f" ]] && grep -q "Managed by SimpleNAS" "$f" || continue
  rm -f "$f"; rmdir "$(dirname "$f")" 2>/dev/null || true
  echo "    removed $(basename "$(dirname "$f")")/simplenas.conf"
done
systemctl daemon-reload
if [[ -d /media/simplenas ]]; then
  for d in /media/simplenas/*/; do [[ -d "$d" ]] && rmdir "$d" 2>/dev/null || true; done
  rmdir /media/simplenas 2>/dev/null || true
fi

step "Removing generated service configuration"
rm -f /etc/exports.d/simplenas.exports
if command -v exportfs >/dev/null; then
  exportfs -ra 2>/dev/null || true
  # Nothing left to export: the NFS server was only running for SimpleNAS.
  [[ -z "$(exportfs 2>/dev/null)" ]] && systemctl disable --now nfs-server 2>/dev/null && echo "    nfs-server stopped (no exports left)" || true
fi
rm -f /etc/sudoers.d/simplenas /etc/sudoers.d/00-simplenas
rm -f /etc/systemd/system/docker.service.d/simplenas.conf /etc/systemd/system/docker.socket.d/simplenas.conf
if command -v ufw >/dev/null && ufw status 2>/dev/null | grep -q "Status: active"; then
  http_port="$(conf_value port | head -1)"
  for p in 80/tcp 443/tcp 139/tcp 445/tcp 137/udp 138/udp 2049/tcp 111/tcp 111/udp 636/tcp 389/tcp 5353/udp 3702/udp 5357/tcp; do
    ufw --force delete allow "$p" >/dev/null 2>&1 || true
  done
  [[ -n "$http_port" ]] && ufw --force delete allow "$http_port/tcp" >/dev/null 2>&1 || true
fi
if [[ -f /etc/ssh/sshd_config.d/10-simplenas.conf ]]; then
  rm -f /etc/ssh/sshd_config.d/10-simplenas.conf
  systemctl reload ssh 2>/dev/null || systemctl reload sshd 2>/dev/null || true
fi
rmdir /etc/systemd/system/docker.socket.d 2>/dev/null || true
rm -f /usr/local/share/ca-certificates/simplenas-ca.crt /etc/ssl/certs/simplenas-ca.pem
# --fresh also drops the hash links the trust store keeps for a removed CA.
command -v update-ca-certificates >/dev/null && update-ca-certificates --fresh >/dev/null 2>&1 || true
getent group nas-docker >/dev/null 2>&1 && [[ "$(getent group nas-docker | cut -d: -f3)" == "10003" ]] && groupdel nas-docker 2>/dev/null || true
if [[ -f /etc/docker/daemon.json ]]; then
  if ! restore /etc/docker/daemon.json '"group": *"nas-docker"'; then
    grep -q '"group": *"nas-docker"' /etc/docker/daemon.json && rm -f /etc/docker/daemon.json || true
  fi
  systemctl daemon-reload
  # docker.socket keeps the old SocketGroup until it is restarted.
  systemctl try-restart docker.socket docker.service 2>/dev/null || true
fi
if [[ -f /etc/samba/smb.conf ]] && grep -q 'SimpleNAS' /etc/samba/smb.conf; then
  if restore /etc/samba/smb.conf SimpleNAS; then
    systemctl start smbd nmbd 2>/dev/null || true
  else
    # Samba was set up by SimpleNAS only: leave a harmless config and stop sharing.
    cat >/etc/samba/smb.conf <<'SMB'
# Written by the SimpleNAS uninstaller: Samba had been set up by SimpleNAS only.
[global]
   workgroup = WORKGROUP
   server role = standalone server
   map to guest = Bad User
SMB
    systemctl disable --now smbd nmbd wsdd-server wsdd 2>/dev/null || true
    echo "    smbd/nmbd and WS-Discovery stopped"
  fi
fi
if [[ -f /etc/sssd/sssd.conf ]] && grep -q 'Managed by SimpleNAS' /etc/sssd/sssd.conf; then
  if restore /etc/sssd/sssd.conf; then
    rm -f /var/lib/sss/db/cache_simplenas.ldb /var/lib/sss/db/timestamps_simplenas.ldb
    systemctl try-restart sssd 2>/dev/null || true
  else
    systemctl disable --now sssd sssd-nss.socket sssd-pam.socket 2>/dev/null || true
    rm -f /etc/sssd/sssd.conf
    # Directory users and their cached credentials must not survive on this host.
    rm -f /var/lib/sss/db/*.ldb /var/lib/sss/mc/* 2>/dev/null || true
    sed -i -E 's/\s+sss\b//g' /etc/nsswitch.conf
    command -v pam-auth-update >/dev/null && pam-auth-update --package --remove sss --remove mkhomedir >/dev/null 2>&1 || true
    echo "    directory logins disabled (sssd, nsswitch, PAM)"
  fi
fi
systemctl reset-failed sssd-nss.socket sssd-pam.socket sssd-nss.service sssd-pam.service 2>/dev/null || true
if [[ $PURGE -ne 1 ]] && systemctl is-enabled slapd >/dev/null 2>&1; then
  # Nobody should keep authenticating against the NAS directory while SimpleNAS is gone.
  systemctl disable --now slapd 2>/dev/null && echo "    slapd stopped (directory data kept for a reinstall)" || true
fi
restore /etc/ldap/ldap.conf || true
if [[ -f /etc/mdadm/mdadm.conf ]]; then
  sed -i '/^# BEGIN SimpleNAS managed arrays/,/^# END SimpleNAS managed arrays/d' /etc/mdadm/mdadm.conf
fi

if [[ $RESTORE -eq 1 && -f $CONF_DIR/disabled-services ]]; then
  step "Re-enabling services"
  while read -r u; do [[ -n "$u" ]] && unit_exists "$u.service" && systemctl enable --now "$u.service" 2>/dev/null && echo "    enabled $u" || true; done <"$CONF_DIR/disabled-services"
  rm -f /etc/cloud/cloud-init.disabled
  if [[ -f $CONF_DIR/masked-units ]]; then
    while read -r u; do [[ -n "$u" ]] && systemctl unmask "$u" 2>/dev/null && echo "    unmasked $u" || true; done <"$CONF_DIR/masked-units"
  fi
  for c in /boot/firmware/config.txt /boot/config.txt; do
    [[ -f "$c" ]] && sed -i '/# SimpleNAS: Wi-Fi disabled/d; /# SimpleNAS: Bluetooth disabled/d; /^dtoverlay=disable-wifi$/d; /^dtoverlay=disable-bt$/d' "$c"
  done
  command -v rfkill >/dev/null && rfkill unblock all || true
fi

if [[ $PURGE -eq 1 ]]; then
  if [[ $DELETE_HOMES -eq 1 ]]; then
    step "Deleting home directories of directory users"
    while read -r h; do
      [[ -n "$h" && "$h" == /*/* && "$h" == "$HOME_BASE"/* ]] || { [[ -n "$h" ]] && echo "    skipped $h (outside $HOME_BASE)"; continue; }
      [[ -d "$h" ]] && rm -rf -- "$h" && echo "    deleted $h" || true
    done <<<"$LDAP_HOMES"
  fi
  step "Purging LDAP directory, configuration and state"
  systemctl disable --now slapd 2>/dev/null || true
  export DEBIAN_FRONTEND=noninteractive
  apt-get -o DPkg::Lock::Timeout=600 purge -y slapd >/dev/null 2>&1 || true
  rm -rf /var/lib/ldap /etc/ldap/slapd.d /etc/ldap/ssl
  # Samba keeps the LDAP admin password and the domain SID in secrets.tdb.
  rm -f /var/lib/samba/private/secrets.tdb /var/lib/samba/private/passdb.tdb
  systemctl try-restart smbd nmbd 2>/dev/null || true
  # Backups and downloaded release archives go with the state.
  rm -rf "$STATE_DIR/backups" "$STATE_DIR/update"
  rm -rf "$CONF_DIR" "$STATE_DIR"
  echo "    removed $CONF_DIR, $STATE_DIR (including backups and update archives), the LDAP database and Samba's directory secrets"
fi
if [[ $REMOVE_PKGS -eq 1 ]]; then
  step "Removing packages"
  export DEBIAN_FRONTEND=noninteractive
  purge=(); keep_data=()
  for p in "${PKG_LIST[@]}"; do
    [[ "$(dpkg-query -W -f='${db:Status-Status}' "$p" 2>/dev/null)" == installed ]] || continue
    # Purging docker.io wipes /var/lib/docker (images, volumes): remove it only.
    case "$p" in docker.io|docker-ce|docker-compose*) keep_data+=("$p");; *) purge+=("$p");; esac
  done
  if ((${#keep_data[@]})); then
    apt-get -q -o DPkg::Lock::Timeout=600 remove -y "${keep_data[@]}" >/dev/null || true
    echo "    removed ${keep_data[*]} (images and volumes in /var/lib/docker kept)"
  fi
  if ((${#purge[@]})); then
    apt-get -q -o DPkg::Lock::Timeout=600 purge -y "${purge[@]}" >/dev/null || true
    echo "    purged ${purge[*]}"
  fi
  apt-get -q -o DPkg::Lock::Timeout=600 autoremove -y >/dev/null 2>&1 || true
  sed -i -E 's/\s+sss\b//g' /etc/nsswitch.conf
fi
echo
[[ -n "$BUSY" ]] && echo "Still mounted because something is using them (unmount by hand, data untouched):$BUSY"
if [[ $PURGE -eq 1 ]]; then
  echo "SimpleNAS removed including the directory. Shares on data disks were left untouched$([[ $DELETE_HOMES -eq 1 ]] || echo "; home directories under $HOME_BASE remain")."
else
  echo "SimpleNAS removed; shares, mounts, the LDAP server and directory logins are off."
  echo "Kept for a reinstall: $CONF_DIR, $STATE_DIR and the LDAP database (remove with --purge)."
  echo "Home directories under $HOME_BASE and data disks were left untouched."
fi
