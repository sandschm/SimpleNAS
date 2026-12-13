#!/usr/bin/env bash
# SimpleNAS installer
# Target: Raspberry Pi 4/5 with Ubuntu Server 24.04 LTS (arm64) or Raspberry Pi OS (Bookworm, 64-bit).
# Idempotent: safe to re-run after updates (git pull && sudo ./install.sh).
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CONF_DIR=/etc/simplenas
CONF="$CONF_DIR/config.yaml"
SECRET="$CONF_DIR/ldap.secret"
BIN=/usr/local/bin/simplenas
STATE_DIR=/var/lib/simplenas
LOG=/var/log/simplenas-install.log

# ----------------------------------------------------------------- options
DOMAIN=""
NETBIOS=""
WORKGROUP="WORKGROUP"
ADMIN_PASSWORD=""
HOME_BASE="/srv/homes"
HTTP_PORT=80
HTTPS_PORT=443
KEEP_WIFI=0
KEEP_BT=0
NO_DOCKER=0
WITH_ZFS=auto
FORCE_BUILD=0
ASSUME_YES=0
KEEP_LOCAL_USERS=0
DISABLE_SERVICES=1

usage() {
  cat <<USAGE
Usage: sudo ./install.sh [options]

  --domain NAME          DNS-style domain for the LDAP base DN (default: simplenas.lan -> dc=simplenas,dc=lan)
  --netbios NAME         Samba/NetBIOS name (default: hostname, max 15 chars). Fixed after install.
  --workgroup NAME       Windows workgroup (default: WORKGROUP)
  --admin-password PASS  password of the local emergency web admin "admin" (default: generated and printed)
  --home-base PATH       location of user home directories (default: /srv/homes)
  --http-port N          web UI HTTP port (default 80);  --https-port N (default 443)
  --keep-wifi            do not disable Wi-Fi          --keep-bluetooth  do not disable Bluetooth
  --no-disable-services  leave all system services as they are (default disables ModemManager, CUPS,
                         triggerhappy, hciuart, Bluetooth, Wi-Fi, snapd and cloud-init)
  --no-docker            skip Docker installation
  --with-zfs / --no-zfs  force ZFS tools on/off (default: on for Ubuntu, off for Raspberry Pi OS)
  --keep-local-users     leave the local login accounts alone (default: take them over into the directory,
                         keeping uid, home, shell and password; uninstall.sh restores them)
  --build                build the binary on this machine even if build/simplenas-linux-arm64 exists
  -y, --yes              non-interactive
USAGE
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --domain) DOMAIN="$2"; shift 2;;
    --netbios) NETBIOS="$2"; shift 2;;
    --workgroup) WORKGROUP="$2"; shift 2;;
    --admin-password) ADMIN_PASSWORD="$2"; shift 2;;
    --home-base) HOME_BASE="$2"; shift 2;;
    --http-port) HTTP_PORT="$2"; shift 2;;
    --https-port) HTTPS_PORT="$2"; shift 2;;
    --keep-wifi) KEEP_WIFI=1; shift;;
    --keep-bluetooth) KEEP_BT=1; shift;;
    --no-disable-services) DISABLE_SERVICES=0; shift;;
    --no-docker) NO_DOCKER=1; shift;;
    --keep-local-users) KEEP_LOCAL_USERS=1; shift;;
    --with-zfs) WITH_ZFS=1; shift;;
    --no-zfs) WITH_ZFS=0; shift;;
    --build) FORCE_BUILD=1; shift;;
    -y|--yes) ASSUME_YES=1; shift;;
    -h|--help) usage; exit 0;;
    *) echo "unknown option: $1" >&2; usage; exit 1;;
  esac
done

# ----------------------------------------------------------------- helpers
c_green=$'\e[32m'; c_yellow=$'\e[33m'; c_red=$'\e[31m'; c_bold=$'\e[1m'; c_off=$'\e[0m'
step() { echo; echo "${c_bold}==> $*${c_off}"; echo "==> $*" >>"$LOG"; }
info() { echo "    $*"; }
warn() { echo "${c_yellow}    ! $*${c_off}"; }
die()  { echo "${c_red}error: $*${c_off}" >&2; exit 1; }
run()  { "$@" >>"$LOG" 2>&1; }
have() { command -v "$1" >/dev/null 2>&1; }
# Random alphanumeric string. Every stage reads its whole input, so nothing
# gets SIGPIPE under `set -o pipefail` (tr | head -c would).
rand_alnum() { head -c "$(( $1 * 3 ))" /dev/urandom | base64 -w0 | tr -dc 'A-Za-z0-9' | cut -c1-"$1"; }
clock_synced() { [[ "$(timedatectl show -p NTPSynchronized --value 2>/dev/null)" == yes ]]; }
# unattended-upgrades starts as soon as a freshly booted system gets online and
# holds the dpkg lock for minutes; wait for it instead of failing.
apt_wait() {
  local waited=0
  have fuser || return 0
  while fuser /var/lib/dpkg/lock-frontend /var/lib/dpkg/lock /var/lib/apt/lists/lock >/dev/null 2>&1; do
    [[ $waited -eq 0 ]] && info "waiting for another package manager (unattended-upgrades?) to finish ..."
    sleep 5; waited=$((waited+5))
    [[ $waited -ge 1800 ]] && die "the dpkg lock is still held after 30 minutes"
  done
  [[ $waited -gt 0 ]] && info "package manager is free again (waited ${waited}s)" || true
}
apt_get() { apt-get -o DPkg::Lock::Timeout=900 "$@"; }
unit_exists() { systemctl list-unit-files --no-legend "$1" 2>/dev/null | grep -q .; }
pkg_available() { apt-cache show "$1" >/dev/null 2>&1; }
pkg_installed() { dpkg -s "$1" >/dev/null 2>&1; }
# backup_once FILE [MARKER]: keep the pre-SimpleNAS version of a config file
# once, so uninstall.sh can put it back. Our own output is never a backup; a
# kept copy that turns out to be ours (older installers saved one) is dropped.
backup_once() {
  local f="$1" marker="${2:-Managed by SimpleNAS}" orig="$1.simplenas-orig"
  if [[ -f "$orig" ]] && grep -q "$marker" "$orig"; then rm -f "$orig"; fi
  [[ -f "$f" && ! -f "$orig" ]] || return 0
  grep -q "$marker" "$f" && return 0
  cp -a "$f" "$orig"
}
ldapi() { ldapmodify -Q -Y EXTERNAL -H ldapi:/// >>"$LOG" 2>&1; }
ldapi_add() { ldapadd -Q -Y EXTERNAL -H ldapi:/// >>"$LOG" 2>&1; }
ldapi_search() { ldapsearch -Q -LLL -Y EXTERNAL -H ldapi:/// "$@" 2>/dev/null; }

# ----------------------------------------------------------------- preflight
[[ $EUID -eq 0 ]] || die "run as root: sudo ./install.sh"
touch "$LOG"; chmod 600 "$LOG"
. /etc/os-release
OS_ID="${ID:-}"; OS_LIKE="${ID_LIKE:-}"
case "$OS_ID" in
  ubuntu) OS=ubuntu;;
  debian|raspbian) OS=debian;;
  *) [[ "$OS_LIKE" == *debian* ]] && OS=debian || die "unsupported distribution: $PRETTY_NAME";;
esac
ARCH="$(uname -m)"
[[ "$ARCH" == "aarch64" ]] || warn "architecture is $ARCH; SimpleNAS targets arm64 (prebuilt binary will not run, use --build)"
[[ "$WITH_ZFS" == auto ]] && { [[ $OS == ubuntu ]] && WITH_ZFS=1 || WITH_ZFS=0; }
HOSTNAME_SHORT="$(hostname -s 2>/dev/null || hostname)"
[[ -n "$NETBIOS" ]] || NETBIOS="$(echo "$HOSTNAME_SHORT" | tr '[:lower:]' '[:upper:]' | tr -c 'A-Z0-9-' '-' | cut -c1-15 | sed 's/-*$//')"
[[ -n "$NETBIOS" ]] || NETBIOS="SIMPLENAS"
NETBIOS="$(echo "$NETBIOS" | tr '[:lower:]' '[:upper:]')"
[[ "$NETBIOS" =~ ^[A-Z0-9][A-Z0-9-]{0,14}$ ]] || die "invalid NetBIOS name '$NETBIOS' (1-15 characters: letters, digits, hyphen)"
[[ "$WORKGROUP" =~ ^[A-Za-z0-9][A-Za-z0-9-]{0,14}$ ]] || die "invalid workgroup '$WORKGROUP'"
WORKGROUP="$(echo "$WORKGROUP" | tr '[:lower:]' '[:upper:]')"
if [[ -z "$DOMAIN" ]]; then
  if [[ -f "$CONF" ]]; then
    DOMAIN="$(grep -m1 -E '^\s*base_dn:' "$CONF" | sed -E 's/.*base_dn:\s*//; s/dc=//g; s/,/./g; s/\s//g; s/"//g' || true)"
  fi
  [[ -n "$DOMAIN" ]] || DOMAIN="$(hostname -d 2>/dev/null || true)"
  [[ -n "$DOMAIN" && "$DOMAIN" == *.* ]] || DOMAIN="simplenas.lan"
fi
BASE_DN="dc=$(echo "$DOMAIN" | sed 's/\./,dc=/g')"
ADMIN_DN="cn=admin,$BASE_DN"
if [[ -f "$CONF" ]]; then
  existing_nb="$(grep -m1 -E '^\s*netbios_name:' "$CONF" | sed -E 's/.*netbios_name:\s*//; s/\s//g; s/"//g' || true)"
  [[ -n "$existing_nb" ]] && NETBIOS="$existing_nb"
fi

# Never cut the connection we are installing over.
DEFAULT_IF="$(ip route show default 2>/dev/null | awk '/default/ {print $5; exit}')"
if [[ -n "$DEFAULT_IF" && -d "/sys/class/net/$DEFAULT_IF/wireless" && $KEEP_WIFI -eq 0 ]]; then
  KEEP_WIFI=1
  warn "the default route uses Wi-Fi ($DEFAULT_IF); Wi-Fi stays enabled (pass --keep-wifi to silence this)"
fi

echo "${c_bold}SimpleNAS installer${c_off}"
info "System:      $PRETTY_NAME ($ARCH)"
info "LDAP base:   $BASE_DN"
info "NetBIOS:     $NETBIOS  (workgroup $WORKGROUP)"
info "Homes:       $HOME_BASE"
info "Web ports:   http $HTTP_PORT / https $HTTPS_PORT"
info "ZFS tools:   $([[ $WITH_ZFS == 1 ]] && echo yes || echo no)   Docker: $([[ $NO_DOCKER == 1 ]] && echo no || echo yes)"
info "Log:         $LOG"
if [[ $ASSUME_YES -ne 1 ]]; then
  read -r -p "Continue? [Y/n] " ans
  [[ -z "$ans" || "$ans" =~ ^[Yy] ]] || exit 1
fi

# ----------------------------------------------------------------- clock
# A Pi has no battery-backed RTC: after a long power-off the clock is in the
# past and apt rejects repository signatures as "not live until ...".
if ! clock_synced; then
  step "Synchronising the system clock"
  if have chronyc; then
    chronyc burst 4/4 >>"$LOG" 2>&1 || true
    for _ in 1 2 3 4 5 6 7 8; do
      sleep 2; chronyc makestep >>"$LOG" 2>&1 || true
      clock_synced && break
    done
  elif unit_exists systemd-timesyncd.service; then
    systemctl restart systemd-timesyncd >>"$LOG" 2>&1 || true
    for _ in 1 2 3 4 5 6 7 8; do sleep 2; clock_synced && break; done
  fi
  if clock_synced; then info "clock synchronised: $(date)"; else warn "clock not synchronised ($(date)); apt may reject repository signatures"; fi
fi

# ----------------------------------------------------------------- packages
step "Installing packages"
export DEBIAN_FRONTEND=noninteractive
export APT_LISTCHANGES_FRONTEND=none
apt_wait
run apt_get update -y

# Secret for the LDAP admin (rootdn). Generated once, reused on re-runs.
install -d -m 0755 "$CONF_DIR"; chmod 0755 "$CONF_DIR"
if [[ ! -s "$SECRET" ]]; then
  ( umask 077; printf '%s' "$(rand_alnum 32)" >"$SECRET" )
fi
chmod 600 "$SECRET"
LDAP_PW="$(cat "$SECRET")"

if ! pkg_installed slapd; then
  debconf-set-selections <<SEL
slapd slapd/no_configuration boolean false
slapd slapd/domain string $DOMAIN
slapd shared/organization string SimpleNAS
slapd slapd/password1 password $LDAP_PW
slapd slapd/password2 password $LDAP_PW
slapd slapd/backend select MDB
slapd slapd/purge_database boolean true
slapd slapd/move_old_database boolean true
slapd slapd/dump_database select when needed
SEL
fi
debconf-set-selections <<SEL
samba-common samba-common/dhcp boolean false
samba-common samba-common/workgroup string $WORKGROUP
samba-common samba-common/do_debconf boolean false
SEL

PKGS=(slapd ldap-utils sssd sssd-ldap sssd-tools libnss-sss libpam-sss libpam-modules
  samba samba-common-bin smbclient acl attr
  nfs-kernel-server nfs-common cifs-utils
  mdadm parted gdisk util-linux e2fsprogs xfsprogs btrfs-progs dosfstools exfatprogs ntfs-3g
  avahi-daemon avahi-utils ca-certificates curl openssl jq rsync)
[[ $NO_DOCKER -eq 1 ]] || PKGS+=(docker.io)
# Remember which packages this host did not have before SimpleNAS, so that
# uninstall.sh --remove-packages takes exactly those and nothing the user
# installed themselves. Recorded once, kept across re-runs.
PKG_RECORD="$CONF_DIR/installed-packages"
NEW_PKGS=()
# A package that was removed but not purged still answers to dpkg -s, so ask for the real status.
pkg_installed() { [[ "$(dpkg-query -W -f='${db:Status-Status}' "$1" 2>/dev/null)" == installed ]]; }
note_new() { local p; for p in "$@"; do pkg_installed "$p" || NEW_PKGS+=("$p"); done; }
note_new "${PKGS[@]}"
run apt_get install -y --no-install-recommends "${PKGS[@]}"
pkg_available samba-vfs-modules && { note_new samba-vfs-modules; run apt_get install -y --no-install-recommends samba-vfs-modules || true; }
# WS-Discovery for Windows network browsing: newer distributions ship the
# systemd unit in wsdd-server, older ones in wsdd itself.
if pkg_available wsdd-server; then note_new wsdd-server; run apt_get install -y --no-install-recommends wsdd-server || true
elif pkg_available wsdd; then note_new wsdd; run apt_get install -y --no-install-recommends wsdd || true; fi
if [[ $NO_DOCKER -eq 0 ]]; then
  if pkg_available docker-compose-v2; then note_new docker-compose-v2; run apt_get install -y --no-install-recommends docker-compose-v2
  elif pkg_available docker-compose; then note_new docker-compose; run apt_get install -y --no-install-recommends docker-compose; warn "docker-compose-v2 not available; installed legacy docker-compose (v1)"
  fi
fi
if [[ $WITH_ZFS -eq 1 ]]; then
  if [[ $OS == ubuntu ]]; then
    note_new zfsutils-linux
    run apt_get install -y --no-install-recommends zfsutils-linux || warn "zfsutils-linux could not be installed"
  else
    if pkg_available zfs-dkms; then
      warn "building ZFS via DKMS on Raspberry Pi OS (this takes a long time and needs kernel headers)"
      note_new raspberrypi-kernel-headers zfs-dkms zfsutils-linux
      run apt_get install -y raspberrypi-kernel-headers zfs-dkms zfsutils-linux || warn "ZFS build failed; continuing without ZFS"
    else
      warn "zfs-dkms not available (enable the 'contrib' component); continuing without ZFS"
    fi
  fi
fi
if ((${#NEW_PKGS[@]})); then
  { [[ -f "$PKG_RECORD" ]] && cat "$PKG_RECORD"; printf '%s\n' "${NEW_PKGS[@]}"; } | grep -v '^$' | sort -u >"$PKG_RECORD.tmp"
  mv "$PKG_RECORD.tmp" "$PKG_RECORD"
fi
info "packages installed$([[ ${#NEW_PKGS[@]} -gt 0 ]] && echo " (${#NEW_PKGS[@]} new, recorded in $PKG_RECORD)")"

# ----------------------------------------------------------------- binary
step "Installing the SimpleNAS binary"
PREBUILT="$SCRIPT_DIR/build/simplenas-linux-arm64"
if [[ $FORCE_BUILD -eq 0 && -x "$PREBUILT" && "$ARCH" == "aarch64" ]]; then
  install -m 0755 "$PREBUILT" "$BIN"
  info "installed prebuilt binary"
else
  info "building from source"
  if [[ ! -f "$SCRIPT_DIR/web/dist/index.html" ]]; then
    if have npm; then
      info "building frontend (npm)"
      (cd "$SCRIPT_DIR/web" && npm ci --no-audit --no-fund >>"$LOG" 2>&1 && npm run build >>"$LOG" 2>&1) || die "frontend build failed (see $LOG)"
    else
      die "web/dist is missing and npm is not installed. Build on your workstation with 'make release' and copy the repository including build/ (or install nodejs/npm here)."
    fi
  fi
  GO=go
  need_go=1
  if have go; then
    gover="$(go version | sed -E 's/.*go([0-9]+)\.([0-9]+).*/\1 \2/')"
    read -r gmaj gmin <<<"$gover"
    [[ $gmaj -gt 1 || ( $gmaj -eq 1 && $gmin -ge 23 ) ]] && need_go=0
  fi
  if [[ $need_go -eq 1 ]]; then
    GOVER="$(curl -fsSL 'https://go.dev/VERSION?m=text' | sed -n 1p)"
    goarch=arm64; [[ "$ARCH" == x86_64 ]] && goarch=amd64; [[ "$ARCH" == armv7l ]] && goarch=armv6l
    info "installing Go toolchain $GOVER to /usr/local/go"
    curl -fsSL "https://go.dev/dl/${GOVER}.linux-${goarch}.tar.gz" -o /tmp/go.tgz
    rm -rf /usr/local/go && tar -C /usr/local -xzf /tmp/go.tgz && rm -f /tmp/go.tgz
    GO=/usr/local/go/bin/go
  fi
  VERSION="$(cd "$SCRIPT_DIR" && git describe --tags --always --dirty 2>/dev/null || echo dev)"
  (cd "$SCRIPT_DIR" && CGO_ENABLED=0 GOFLAGS=-mod=mod $GO build -trimpath -ldflags "-s -w -X main.Version=$VERSION" -o "$BIN" ./cmd/simplenas) >>"$LOG" 2>&1 || die "go build failed (see $LOG)"
  info "built and installed $BIN"
fi

# ----------------------------------------------------------------- config
step "Writing configuration"
install -d -m 0750 "$STATE_DIR" "$CONF_DIR/credentials"
# sssd runs as its own user and must read the CA, so tls/ is world-readable;
# the private keys are 0600.
install -d -m 0755 "$CONF_DIR/tls"; chmod 0755 "$CONF_DIR/tls"
install -d -m 0755 "$HOME_BASE" /media/simplenas
if [[ ! -f "$CONF" ]]; then
  cat >"$CONF" <<YAML
# SimpleNAS configuration. Managed by the web UI; keep this file private (contains the local admin hash).
state_dir: $STATE_DIR
http:
  enabled: true
  port: $HTTP_PORT
  redirect_https: true
https:
  enabled: true
  port: $HTTPS_PORT
  cert_file: $CONF_DIR/tls/server.crt
  key_file: $CONF_DIR/tls/server.key
  ca_file: $CONF_DIR/tls/ca.crt
  ca_key_file: $CONF_DIR/tls/ca.key
ldap:
  uri: ldaps://localhost
  base_dn: $BASE_DN
  admin_dn: $ADMIN_DN
  admin_password_file: $SECRET
  ca_file: $CONF_DIR/tls/ca.crt
  cert_file: $CONF_DIR/tls/ldap.crt
  key_file: $CONF_DIR/tls/ldap.key
  users_ou: ou=users
  groups_ou: ou=groups
  uid_min: 10000
  gid_min: 10100
  users_group: nas-users
  admin_group: nas-admins
  sudo_group: nas-sudo
  docker_group: nas-docker
  home_base: $HOME_BASE
  default_shell: /bin/bash
  nologin_shell: /usr/sbin/nologin
  skel_dir: /etc/skel
samba:
  workgroup: $WORKGROUP
  netbios_name: $NETBIOS
  server_string: SimpleNAS
  conf_file: /etc/samba/smb.conf
  homes_share: true
nfs:
  exports_file: /etc/exports.d/simplenas.exports
  default_clients: ""
storage:
  mount_base: /media/simplenas
  unit_dir: /etc/systemd/system
  credentials_dir: $CONF_DIR/credentials
  mdadm_conf: /etc/mdadm/mdadm.conf
docker:
  socket: /var/run/docker.sock
local_admin:
  enabled: true
  username: admin
  password_hash: ""
session:
  ttl_hours: 12
services:
  optional: [bluetooth, hciuart, wpa_supplicant, ModemManager, cups, cups-browsed, triggerhappy, snapd, avahi-daemon, nfs-server, smbd, nmbd, wsdd-server, wsdd, docker, slapd, sssd]
YAML
  chmod 600 "$CONF"
  info "created $CONF"
else
  info "keeping existing $CONF"
fi

# ----------------------------------------------------------------- certificates
step "Creating TLS certificates (CA + server)"
"$BIN" -config "$CONF" certs >>"$LOG" 2>&1 || die "certificate creation failed (see $LOG)"
chmod 0644 "$CONF_DIR"/tls/*.crt; chmod 0600 "$CONF_DIR"/tls/*.key
info "CA: $CONF_DIR/tls/ca.crt"
if have update-ca-certificates; then
  install -d /usr/local/share/ca-certificates
  install -m 0644 "$CONF_DIR/tls/ca.crt" /usr/local/share/ca-certificates/simplenas-ca.crt
  run update-ca-certificates || true
  info "CA added to the system trust store"
fi

# ----------------------------------------------------------------- slapd
step "Configuring OpenLDAP (slapd)"
systemctl enable --now slapd >>"$LOG" 2>&1
sleep 1
current_suffix="$(ldapi_search -b 'olcDatabase={1}mdb,cn=config' olcSuffix | awk '/^olcSuffix:/{print $2}')"
if [[ -z "$current_suffix" ]]; then
  die "slapd has no database configured. Run: sudo dpkg-reconfigure slapd (domain $DOMAIN) and re-run the installer."
fi
if [[ "${current_suffix,,}" != "${BASE_DN,,}" ]]; then
  die "slapd is configured with suffix '$current_suffix' but the installer expects '$BASE_DN'. Re-run with --domain matching the existing suffix, or reconfigure slapd (dpkg-reconfigure slapd)."
fi
# rootdn password always follows our secret file (idempotent)
ROOT_HASH="$(slappasswd -s "$LDAP_PW")"
ldapi <<LDIF || die "setting the LDAP admin password failed (see $LOG)"
dn: olcDatabase={1}mdb,cn=config
changetype: modify
replace: olcRootDN
olcRootDN: $ADMIN_DN
-
replace: olcRootPW
olcRootPW: $ROOT_HASH
LDIF
# Samba schema
if ! ldapi_search -b cn=schema,cn=config '(cn=*samba*)' dn | grep -q '^dn:'; then
  SCHEMA=""
  for cand in /usr/share/doc/samba/examples/LDAP/samba.ldif /usr/share/doc/samba/examples/LDAP/samba.ldif.gz; do
    [[ -f "$cand" ]] && SCHEMA="$cand" && break
  done
  if [[ -z "$SCHEMA" ]]; then
    # minimal images exclude /usr/share/doc; extract the schema from the package itself
    info "samba.ldif not installed; extracting it from the samba package"
    tmpd="$(mktemp -d)"
    (cd "$tmpd" && apt_get download samba >>"$LOG" 2>&1 && dpkg-deb --fsys-tarfile samba_*.deb | tar -x --wildcards './usr/share/doc/samba/examples/LDAP/samba.ldif*' 2>>"$LOG") || true
    for cand in "$tmpd"/usr/share/doc/samba/examples/LDAP/samba.ldif "$tmpd"/usr/share/doc/samba/examples/LDAP/samba.ldif.gz; do
      [[ -f "$cand" ]] && SCHEMA="$cand" && break
    done
  fi
  [[ -n "$SCHEMA" ]] || die "samba.ldif not found (samba package docs missing?)"
  zcat -f "$SCHEMA" | ldapi_add || die "loading samba schema failed (see $LOG)"
  info "samba schema loaded"
fi
# indexes (ignore 'already exists')
for idx in "uid eq" "uidNumber eq" "gidNumber eq" "memberUid eq" "sambaSID eq" "sambaPrimaryGroupSID eq" "sambaDomainName eq" "cn eq,sub" "mail eq"; do
  ldapi <<LDIF || true
dn: olcDatabase={1}mdb,cn=config
changetype: modify
add: olcDbIndex
olcDbIndex: $idx
LDIF
done
# TLS, require encryption for the data database, ACLs for password hashes
ldapi <<LDIF || true
dn: cn=config
changetype: modify
replace: olcTLSCACertificateFile
olcTLSCACertificateFile: /etc/ldap/ssl/ca.crt
-
replace: olcTLSCertificateFile
olcTLSCertificateFile: /etc/ldap/ssl/server.crt
-
replace: olcTLSCertificateKeyFile
olcTLSCertificateKeyFile: /etc/ldap/ssl/server.key
-
replace: olcTLSVerifyClient
olcTLSVerifyClient: never
-
replace: olcLocalSSF
olcLocalSSF: 128
LDIF
ldapi <<LDIF || die "configuring LDAP security/ACLs failed (see $LOG)"
dn: olcDatabase={1}mdb,cn=config
changetype: modify
replace: olcSecurity
olcSecurity: ssf=128
-
replace: olcAccess
olcAccess: {0}to attrs=userPassword,sambaNTPassword,sambaLMPassword,sambaPasswordHistory by self write by anonymous auth by * none
olcAccess: {1}to attrs=shadowLastChange,sambaPwdLastSet by self write by * read
olcAccess: {2}to * by * read
LDIF
# listeners: plain ldap (StartTLS enforced by ssf), ldaps, ldapi
if grep -q '^SLAPD_SERVICES=' /etc/default/slapd; then
  sed -i 's#^SLAPD_SERVICES=.*#SLAPD_SERVICES="ldap:/// ldaps:/// ldapi:///"#' /etc/default/slapd
else
  echo 'SLAPD_SERVICES="ldap:/// ldaps:/// ldapi:///"' >>/etc/default/slapd
fi
# client defaults for libldap (used by Samba and ldap-utils)
backup_once /etc/ldap/ldap.conf
cat >/etc/ldap/ldap.conf <<CONF
# Managed by SimpleNAS
BASE $BASE_DN
URI ldaps://localhost
TLS_CACERT $CONF_DIR/tls/ca.crt
TLS_REQCERT demand
CONF
systemctl restart slapd
sleep 1
ldapwhoami -x -H ldaps://localhost -D "$ADMIN_DN" -w "$LDAP_PW" >>"$LOG" 2>&1 || die "LDAPS bind as $ADMIN_DN failed (see $LOG)"
info "slapd ready (ldaps://localhost, suffix $BASE_DN)"

# ----------------------------------------------------------------- simplenas init
step "Initialising SimpleNAS (directory entries, Samba domain, configs)"
# init overwrites smb.conf; keep the distribution's file for uninstall.sh.
backup_once /etc/samba/smb.conf SimpleNAS
GEN_PW=0
if [[ -z "$ADMIN_PASSWORD" ]] && ! grep -qE '^\s*password_hash:\s*"\$2' "$CONF" 2>/dev/null && ! grep -qE "^\s*password_hash:\s*\\\$2" "$CONF"; then
  ADMIN_PASSWORD="$(rand_alnum 14)"
  GEN_PW=1
fi
if [[ -n "$ADMIN_PASSWORD" ]]; then
  printf '%s\n' "$ADMIN_PASSWORD" | "$BIN" -config "$CONF" init --local-admin-password-stdin >>"$LOG" 2>&1 || die "simplenas init failed (see $LOG)"
else
  "$BIN" -config "$CONF" init >>"$LOG" 2>&1 || die "simplenas init failed (see $LOG)"
fi
info "directory, Samba SID and smb.conf prepared"

# ----------------------------------------------------------------- sssd
step "Configuring SSSD (LDAP users on this host)"
backup_once /etc/sssd/sssd.conf
install -d -m 0700 /etc/sssd
cat >/etc/sssd/sssd.conf <<CONF
# Managed by SimpleNAS
[sssd]
config_file_version = 2
domains = simplenas

[nss]
filter_users = root
filter_groups = root

[pam]
offline_credentials_expiration = 7

[domain/simplenas]
id_provider = ldap
auth_provider = ldap
chpass_provider = ldap
access_provider = ldap
ldap_access_order = filter
ldap_access_filter = (&(objectClass=posixAccount)(loginShell=*)(!(loginShell=/usr/sbin/nologin)))
ldap_uri = ldaps://localhost
ldap_search_base = $BASE_DN
ldap_schema = rfc2307
ldap_tls_cacert = $CONF_DIR/tls/ca.crt
ldap_tls_reqcert = demand
ldap_id_use_start_tls = false
cache_credentials = true
enumerate = false
entry_cache_timeout = 300
default_shell = /usr/sbin/nologin
fallback_homedir = $HOME_BASE/%u
CONF
chmod 600 /etc/sssd/sssd.conf
for db in passwd group shadow; do
  grep -qE "^$db:.*\bsss\b" /etc/nsswitch.conf || sed -i -E "s/^($db:\s+.*)$/\1 sss/" /etc/nsswitch.conf
done
pam-auth-update --package --enable mkhomedir --enable sss >>"$LOG" 2>&1 || true
systemctl enable --now sssd >>"$LOG" 2>&1
systemctl restart sssd
# Debian/Ubuntu start the nss/pam responders through socket units.
for sock in sssd-nss.socket sssd-pam.socket; do
  unit_exists "$sock" || continue
  systemctl reset-failed "$sock" >>"$LOG" 2>&1 || true
  systemctl enable "$sock" >>"$LOG" 2>&1 || true
  # A socket cannot bind while its responder service still runs: stop the
  # service first, then (re)start the socket, which starts it on demand.
  if ! systemctl is-active --quiet "$sock"; then
    systemctl stop "${sock%.socket}.service" >>"$LOG" 2>&1 || true
    systemctl start "$sock" >>"$LOG" 2>&1 || warn "$sock could not be started"
  fi
done
sleep 2
if getent group nas-users >/dev/null 2>&1; then
  info "sssd resolves LDAP groups"
else
  warn "sssd does not resolve LDAP groups yet (journalctl -u sssd)"
fi
# Directory users log in with their LDAP password; Ubuntu cloud images switch
# password authentication off in 50-cloud-init.conf. sshd takes the first value
# it sees, so a drop-in sorting before it wins.
install -d -m 0755 /etc/ssh/sshd_config.d
cat >/etc/ssh/sshd_config.d/10-simplenas.conf <<SSHD
# Managed by SimpleNAS: LDAP users authenticate through PAM/SSSD.
PasswordAuthentication yes
KbdInteractiveAuthentication yes
UsePAM yes
SSHD
if sshd -t >>"$LOG" 2>&1; then
  systemctl reload ssh >>"$LOG" 2>&1 || systemctl reload sshd >>"$LOG" 2>&1 || true
  info "sshd accepts password logins for directory users"
else
  rm -f /etc/ssh/sshd_config.d/10-simplenas.conf
  warn "sshd configuration test failed; password login for LDAP users not enabled"
fi
# Named 00-… so that more specific rules in later files (per-user NOPASSWD
# entries, for example) keep winning over this general group rule.
rm -f /etc/sudoers.d/simplenas
cat >/etc/sudoers.d/00-simplenas <<SUDO
# Managed by SimpleNAS: members of the LDAP group nas-sudo may use sudo
%nas-sudo ALL=(ALL:ALL) ALL
SUDO
chmod 0440 /etc/sudoers.d/00-simplenas
info "sssd running; group nas-sudo may use sudo"

# ----------------------------------------------------------------- local accounts
MIGRATED=""
if [[ $KEEP_LOCAL_USERS -eq 0 ]]; then
  step "Taking the local login accounts over into the directory"
  plan="$("$BIN" migrate-users --dry-run 2>>"$LOG" || true)"
  if [[ -z "$plan" || "$plan" == "no local login accounts to take over" ]]; then
    info "no local login accounts to take over"
  else
    echo "$plan" | sed 's/^/    /'
    echo "    They keep uid, home, shell and password (SSH, sudo, web UI); SMB works once a new password is set in SimpleNAS."
    echo "    uninstall.sh puts them back as local accounts. Skip with --keep-local-users."
    go=1
    if [[ $ASSUME_YES -ne 1 ]]; then read -r -p "    Take them over now? [Y/n] " ans; [[ -z "$ans" || "$ans" =~ ^[Yy] ]] || go=0; fi
    if [[ $go -eq 1 ]]; then
      if out="$("$BIN" migrate-users 2>>"$LOG")"; then
        echo "$out" | sed 's/^/    /'
        MIGRATED="$(echo "$out" | awk '/^✔/ && /taken over/ {print $2}' | tr '\n' ' ')"
      else
        echo "$out" | sed 's/^/    /'; warn "some accounts were not taken over (local accounts kept); see $LOG"
      fi
    else
      info "local accounts left alone"
    fi
  fi
fi

# ----------------------------------------------------------------- samba / nfs / avahi
step "Enabling Samba, NFS and mDNS"
systemctl enable --now smbd nmbd >>"$LOG" 2>&1
systemctl restart smbd nmbd
# WS-Discovery: the unit is wsdd-server.service (newer) or wsdd.service (older).
WSDD_UNIT=""
for u in wsdd-server.service wsdd.service; do unit_exists "$u" && { WSDD_UNIT="$u"; break; }; done
[[ -n "$WSDD_UNIT" ]] && { systemctl enable --now "$WSDD_UNIT" >>"$LOG" 2>&1 || warn "$WSDD_UNIT could not be started"; }
unit_exists nfs-server.service && systemctl enable --now nfs-server >>"$LOG" 2>&1 || true
systemctl enable --now avahi-daemon >>"$LOG" 2>&1 || true
"$BIN" -config "$CONF" render >>"$LOG" 2>&1 || true
info "smbd/nmbd${WSDD_UNIT:+/${WSDD_UNIT%.service}}, nfs-server, avahi active"

# ----------------------------------------------------------------- docker
if [[ $NO_DOCKER -eq 0 ]]; then
  step "Configuring Docker (socket group nas-docker)"
  install -d /etc/docker /etc/systemd/system/docker.service.d
  if [[ -f /etc/docker/daemon.json ]] && have jq; then
    backup_once /etc/docker/daemon.json '"group": *"nas-docker"'
    jq '. + {"group":"nas-docker","log-driver":"json-file","log-opts":{"max-size":"10m","max-file":"3"}}' /etc/docker/daemon.json >/etc/docker/daemon.json.tmp && mv /etc/docker/daemon.json.tmp /etc/docker/daemon.json
  else
    cat >/etc/docker/daemon.json <<JSON
{
  "group": "nas-docker",
  "log-driver": "json-file",
  "log-opts": { "max-size": "10m", "max-file": "3" }
}
JSON
  fi
  # The socket group lives in LDAP (gid 10003). A local group with the same
  # name and gid guarantees dockerd can resolve it even before slapd/sssd
  # are up; memberships still come from the directory.
  if ! getent group nas-docker >/dev/null 2>&1 || [[ "$(getent group nas-docker | cut -d: -f3)" != "10003" ]]; then
    groupadd -g 10003 nas-docker 2>>"$LOG" || warn "could not create local fallback group nas-docker (gid 10003 taken?)"
  fi
  cat >/etc/systemd/system/docker.service.d/simplenas.conf <<CONF
# Managed by SimpleNAS: the socket group is resolved via LDAP/SSSD.
[Unit]
After=slapd.service sssd.service
Wants=slapd.service sssd.service
CONF
  # docker.io uses systemd socket activation; the socket unit's group wins
  # over "group" in daemon.json, so override it as well.
  if unit_exists docker.socket; then
    install -d /etc/systemd/system/docker.socket.d
    cat >/etc/systemd/system/docker.socket.d/simplenas.conf <<CONF
# Managed by SimpleNAS: members of the LDAP group nas-docker may use Docker.
[Socket]
SocketGroup=nas-docker
CONF
  fi
  systemctl daemon-reload
  systemctl enable docker >>"$LOG" 2>&1
  systemctl stop docker.service docker.socket >>"$LOG" 2>&1 || true
  if unit_exists docker.socket; then systemctl start docker.socket >>"$LOG" 2>&1 || true; fi
  systemctl start docker || warn "docker failed to start (see journalctl -u docker)"
  info "docker: $(docker --version 2>/dev/null || echo installed)"
fi

# ----------------------------------------------------------------- systemd service
step "Installing the simplenas service"
install -m 0644 "$SCRIPT_DIR/scripts/simplenas.service" /etc/systemd/system/simplenas.service
systemctl daemon-reload
systemctl enable simplenas >>"$LOG" 2>&1
systemctl restart simplenas
sleep 2
systemctl is-active --quiet simplenas || { journalctl -u simplenas -n 30 --no-pager; die "simplenas did not start"; }
info "simplenas service running"

# ----------------------------------------------------------------- firewall
if have ufw && ufw status 2>/dev/null | grep -q "Status: active"; then
  step "Opening firewall ports (ufw)"
  for p in "$HTTP_PORT/tcp" "$HTTPS_PORT/tcp" 139/tcp 445/tcp 137/udp 138/udp 2049/tcp 111/tcp 111/udp 636/tcp 389/tcp 5353/udp 3702/udp 5357/tcp; do
    run ufw allow "$p" || true
  done
fi

# ----------------------------------------------------------------- trim services
if [[ $DISABLE_SERVICES -eq 1 ]]; then
  step "Disabling unneeded services"
  DISABLED_LIST="$CONF_DIR/disabled-services"
  touch "$DISABLED_LIST"
  OFF=(ModemManager cups cups-browsed triggerhappy hciuart)
  [[ $KEEP_BT -eq 1 ]] || OFF+=(bluetooth)
  [[ $KEEP_WIFI -eq 1 ]] || OFF+=(wpa_supplicant)
  for u in "${OFF[@]}"; do
    if unit_exists "$u.service" && systemctl is-enabled --quiet "$u.service" 2>/dev/null; then
      systemctl disable --now "$u.service" >>"$LOG" 2>&1 || true
      grep -qx "$u" "$DISABLED_LIST" || echo "$u" >>"$DISABLED_LIST"
      info "disabled $u"
    fi
  done
  if [[ $OS == ubuntu ]] && pkg_installed snapd; then
    systemctl disable --now snapd.service snapd.socket snapd.seeded.service >>"$LOG" 2>&1 || true
    apt_wait; run apt_get purge -y snapd || true
    info "removed snapd"
  fi
  if [[ -d /etc/cloud ]] && [[ ! -f /etc/cloud/cloud-init.disabled ]]; then
    touch /etc/cloud/cloud-init.disabled
    info "cloud-init disabled for future boots"
  fi
  CFG_TXT=""
  for c in /boot/firmware/config.txt /boot/config.txt; do [[ -f "$c" ]] && CFG_TXT="$c" && break; done
  if [[ -n "$CFG_TXT" ]]; then
    if [[ $KEEP_WIFI -eq 0 ]] && ! grep -q '^dtoverlay=disable-wifi' "$CFG_TXT"; then
      printf '\n[all]\n# SimpleNAS: Wi-Fi disabled (remove to re-enable)\ndtoverlay=disable-wifi\n' >>"$CFG_TXT"; info "Wi-Fi disabled in $CFG_TXT (effective after reboot)"
    fi
    if [[ $KEEP_BT -eq 0 ]] && ! grep -q '^dtoverlay=disable-bt' "$CFG_TXT"; then
      printf '\n[all]\n# SimpleNAS: Bluetooth disabled (remove to re-enable)\ndtoverlay=disable-bt\n' >>"$CFG_TXT"; info "Bluetooth disabled in $CFG_TXT (effective after reboot)"
    fi
  fi
  have rfkill && { [[ $KEEP_WIFI -eq 1 ]] || rfkill block wifi 2>/dev/null || true; [[ $KEEP_BT -eq 1 ]] || rfkill block bluetooth 2>/dev/null || true; }
fi

# ----------------------------------------------------------------- done
IP="$(hostname -I 2>/dev/null | awk '{print $1}')"
echo
echo "${c_green}${c_bold}SimpleNAS is installed.${c_off}"
echo
echo "  Web UI:        https://${IP:-<ip>}/   (also http://${HOSTNAME_SHORT}.local/)"
if [[ $GEN_PW -eq 1 ]]; then
  echo "  Emergency admin: admin / ${c_bold}${ADMIN_PASSWORD}${c_off}   <- write this down; it is not stored in clear text"
elif [[ -n "$ADMIN_PASSWORD" ]]; then
  echo "  Emergency admin: admin / (the password you passed)"
else
  echo "  Emergency admin: admin / (unchanged)"
fi
echo "  LDAP:          ldaps://${IP:-<ip>}  base $BASE_DN  admin $ADMIN_DN"
echo "  LDAP secret:   $SECRET   CA certificate: $CONF_DIR/tls/ca.crt"
echo "  SMB:           \\\\${IP:-<ip>}\\<share>   workgroup $WORKGROUP, NetBIOS $NETBIOS"
echo
echo "  Next: open the web UI, create users under 'Users' (admin flag = nas-admins), then shares or run the USB wizard."
[[ -n "$MIGRATED" ]] && echo "  Taken over from this host: ${MIGRATED}(same passwords; set a new password in 'Users' before using SMB)."
[[ $DISABLE_SERVICES -eq 1 && ( $KEEP_WIFI -eq 0 || $KEEP_BT -eq 0 ) ]] && echo "  A reboot applies the Wi-Fi/Bluetooth hardware switch-off."
echo
