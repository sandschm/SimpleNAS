#!/usr/bin/env bash
# SimpleNAS uninstaller.
#   sudo ./uninstall.sh                 remove the service, binary and generated configs; keep LDAP data and packages
#   sudo ./uninstall.sh --purge         additionally remove the LDAP directory, SimpleNAS config and state
#   sudo ./uninstall.sh --purge --remove-packages   also apt-purge slapd, sssd, samba, nfs, docker, ...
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
CONF_DIR=/etc/simplenas; STATE_DIR=/var/lib/simplenas; BIN=/usr/local/bin/simplenas
CONF="$CONF_DIR/config.yaml"
step() { echo; echo "==> $*"; }
unit_exists() { systemctl list-unit-files --no-legend "$1" 2>/dev/null | grep -q .; }
restore() { [[ -f "$1.simplenas-orig" ]] && mv -f "$1.simplenas-orig" "$1" && echo "    restored $1" || true; }
conf_value() { grep -m1 -E "^\s*$1:" "$CONF" 2>/dev/null | sed -E "s/^\s*$1:\s*//; s/\s+\$//; s/\"//g" || true; }
BASE_DN="$(conf_value base_dn)"
HOME_BASE="$(conf_value home_base)"; [[ -n "$HOME_BASE" ]] || HOME_BASE=/srv/homes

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

step "Stopping SimpleNAS"
systemctl disable --now simplenas 2>/dev/null || true
rm -f /etc/systemd/system/simplenas.service "$BIN"

step "Removing managed mounts"
for unit in /etc/systemd/system/*.automount /etc/systemd/system/*.mount; do
  [[ -f "$unit" ]] || continue
  grep -q '^X-SimpleNAS-ID=' "$unit" || continue
  name="$(basename "$unit")"
  systemctl disable --now "$name" 2>/dev/null || true
  rm -f "$unit"
  echo "    removed $name"
done
systemctl daemon-reload
if [[ -d /media/simplenas ]]; then
  for d in /media/simplenas/*/; do [[ -d "$d" ]] && rmdir "$d" 2>/dev/null || true; done
  rmdir /media/simplenas 2>/dev/null || true
fi

step "Removing generated service configuration"
rm -f /etc/exports.d/simplenas.exports && (command -v exportfs >/dev/null && exportfs -ra 2>/dev/null || true)
rm -f /etc/sudoers.d/simplenas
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
if [[ -f /usr/local/share/ca-certificates/simplenas-ca.crt ]]; then
  rm -f /usr/local/share/ca-certificates/simplenas-ca.crt
  update-ca-certificates >/dev/null 2>&1 || true
fi
getent group nas-docker >/dev/null 2>&1 && [[ "$(getent group nas-docker | cut -d: -f3)" == "10003" ]] && groupdel nas-docker 2>/dev/null || true
if [[ -f /etc/docker/daemon.json ]]; then
  if [[ -f /etc/docker/daemon.json.simplenas-orig ]]; then restore /etc/docker/daemon.json
  elif grep -q '"group": "nas-docker"' /etc/docker/daemon.json; then rm -f /etc/docker/daemon.json; fi
  systemctl daemon-reload
  # docker.socket keeps the old SocketGroup until it is restarted.
  systemctl try-restart docker.socket docker.service 2>/dev/null || true
fi
if [[ -f /etc/samba/smb.conf ]] && grep -q 'Managed by SimpleNAS' /etc/samba/smb.conf; then
  if [[ -f /etc/samba/smb.conf.simplenas-orig ]]; then restore /etc/samba/smb.conf
  else
    cat >/etc/samba/smb.conf <<'SMB'
[global]
   workgroup = WORKGROUP
   server role = standalone server
   map to guest = Bad User
SMB
  fi
  systemctl try-restart smbd nmbd 2>/dev/null || true
fi
if [[ -f /etc/sssd/sssd.conf ]] && grep -q 'Managed by SimpleNAS' /etc/sssd/sssd.conf; then
  if [[ -f /etc/sssd/sssd.conf.simplenas-orig ]]; then restore /etc/sssd/sssd.conf; systemctl try-restart sssd 2>/dev/null || true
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
restore /etc/ldap/ldap.conf
if [[ -f /etc/mdadm/mdadm.conf ]]; then
  sed -i '/^# BEGIN SimpleNAS managed arrays/,/^# END SimpleNAS managed arrays/d' /etc/mdadm/mdadm.conf
fi

if [[ $RESTORE -eq 1 && -f $CONF_DIR/disabled-services ]]; then
  step "Re-enabling services"
  while read -r u; do [[ -n "$u" ]] && unit_exists "$u.service" && systemctl enable --now "$u.service" 2>/dev/null && echo "    enabled $u" || true; done <"$CONF_DIR/disabled-services"
  rm -f /etc/cloud/cloud-init.disabled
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
  rm -rf "$CONF_DIR" "$STATE_DIR"
  echo "    removed $CONF_DIR, $STATE_DIR, the LDAP database and Samba's directory secrets"
fi
if [[ $REMOVE_PKGS -eq 1 ]]; then
  step "Removing packages"
  export DEBIAN_FRONTEND=noninteractive
  apt-get -o DPkg::Lock::Timeout=600 purge -y sssd sssd-ldap sssd-tools libnss-sss libpam-sss samba samba-common-bin smbclient nfs-kernel-server cifs-utils docker.io docker-compose-v2 docker-compose wsdd-server wsdd 2>/dev/null || true
  apt-get -o DPkg::Lock::Timeout=600 autoremove -y >/dev/null 2>&1 || true
  sed -i -E 's/\s+sss\b//g' /etc/nsswitch.conf
fi
echo
if [[ $PURGE -eq 1 ]]; then
  echo "SimpleNAS removed including the directory. Shares on data disks were left untouched$([[ $DELETE_HOMES -eq 1 ]] || echo "; home directories under $HOME_BASE remain")."
else
  echo "SimpleNAS removed; shares, mounts and directory logins are off. Kept for a reinstall: $CONF_DIR, $STATE_DIR and the LDAP directory (remove with --purge)."
  echo "Home directories under $HOME_BASE and data disks were left untouched."
fi
