#!/usr/bin/env bash
# SimpleNAS client join script for Linux (Debian/Ubuntu/Raspberry Pi OS, Fedora/RHEL).
# Configures SSSD so that SimpleNAS LDAP users can log in on this machine.
#
# Usage (standalone):  sudo ./join-linux.sh --server nas.local --base-dn dc=simplenas,dc=lan --ca-file ca.crt [--sudo] [--docker]
# When downloaded from the SimpleNAS web UI the values below are pre-filled.
set -euo pipefail

#__SIMPLENAS_VARS__
SERVER="${SERVER:-}"
BASE_DN="${BASE_DN:-}"
CA_PEM="${CA_PEM:-}"
CA_FILE=""
SUDO_GROUP="${SUDO_GROUP:-nas-sudo}"
DOCKER_GROUP="${DOCKER_GROUP:-nas-docker}"
ENABLE_SUDO=0
ENABLE_DOCKER=0

while [[ $# -gt 0 ]]; do
  case "$1" in
    --server) SERVER="$2"; shift 2;;
    --base-dn) BASE_DN="$2"; shift 2;;
    --ca-file) CA_FILE="$2"; shift 2;;
    --sudo) ENABLE_SUDO=1; shift;;
    --docker) ENABLE_DOCKER=1; shift;;
    -h|--help) sed -n '2,8p' "$0"; exit 0;;
    *) echo "unknown option $1" >&2; exit 1;;
  esac
done

[[ $EUID -eq 0 ]] || { echo "run as root (sudo)" >&2; exit 1; }
[[ -n "$SERVER" && -n "$BASE_DN" ]] || { echo "--server and --base-dn are required" >&2; exit 1; }
if [[ -z "$CA_PEM" ]]; then
  [[ -n "$CA_FILE" && -f "$CA_FILE" ]] || { echo "--ca-file is required" >&2; exit 1; }
  CA_PEM="$(cat "$CA_FILE")"
fi

. /etc/os-release
LOG=/var/log/simplenas-join.log
echo "==> Installing SSSD (package output in $LOG)"
case "${ID_LIKE:-$ID}" in
  *debian*|*ubuntu*)
    export DEBIAN_FRONTEND=noninteractive
    apt-get update -qq >>"$LOG" 2>&1
    apt-get install -y -qq --no-install-recommends sssd sssd-ldap libnss-sss libpam-sss ca-certificates >>"$LOG" 2>&1
    CA_DST=/usr/local/share/ca-certificates/simplenas-ca.crt
    printf '%s\n' "$CA_PEM" > "$CA_DST"
    update-ca-certificates >>"$LOG" 2>&1
    CA_PATH=/etc/ssl/certs/ca-certificates.crt
    ;;
  *fedora*|*rhel*|*centos*)
    dnf install -y -q sssd sssd-ldap oddjob-mkhomedir >>"$LOG" 2>&1
    CA_DST=/etc/pki/ca-trust/source/anchors/simplenas-ca.crt
    printf '%s\n' "$CA_PEM" > "$CA_DST"
    update-ca-trust >>"$LOG" 2>&1
    CA_PATH=/etc/pki/tls/certs/ca-bundle.crt
    ;;
  *) echo "unsupported distribution: $ID" >&2; exit 1;;
esac

# Where systemd socket units exist (Debian, Ubuntu, Fedora) the responders are
# socket-activated; a "services" line would start them twice and the sockets fail.
SERVICES_LINE="services = nss, pam"
if systemctl list-unit-files --no-legend sssd-nss.socket sssd-pam.socket 2>/dev/null | grep -q .; then
  SERVICES_LINE=""
fi

echo "==> Writing /etc/sssd/sssd.conf"
install -d -m 0700 /etc/sssd
cat > /etc/sssd/sssd.conf <<CONF
[sssd]
config_file_version = 2
${SERVICES_LINE}
domains = simplenas

[domain/simplenas]
id_provider = ldap
auth_provider = ldap
chpass_provider = ldap
# Same rule as on the NAS: only accounts with "local login" (a real shell) may log in.
access_provider = ldap
ldap_access_order = filter
ldap_access_filter = (&(objectClass=posixAccount)(loginShell=*)(!(loginShell=/usr/sbin/nologin)))
ldap_uri = ldaps://${SERVER}
ldap_search_base = ${BASE_DN}
ldap_schema = rfc2307
ldap_tls_cacert = ${CA_PATH}
ldap_tls_reqcert = demand
ldap_id_use_start_tls = false
cache_credentials = true
enumerate = false
entry_cache_timeout = 300
# Home directories live on this machine, not at the NAS path stored in LDAP.
override_homedir = /home/%u
fallback_homedir = /home/%u
default_shell = /bin/bash
ldap_user_shell = loginShell
CONF
chmod 0600 /etc/sssd/sssd.conf

echo "==> Enabling home directory creation at first login"
if command -v pam-auth-update >/dev/null 2>&1; then
  pam-auth-update --package --enable mkhomedir --enable sss >/dev/null 2>&1 || true
elif command -v authselect >/dev/null 2>&1; then
  authselect select sssd with-mkhomedir --force >/dev/null
  systemctl enable --now oddjobd >/dev/null 2>&1 || true
fi

if [[ $ENABLE_SUDO -eq 1 ]]; then
  echo "==> Allowing group ${SUDO_GROUP} to use sudo"
  printf '%%%s ALL=(ALL:ALL) ALL\n' "$SUDO_GROUP" > /etc/sudoers.d/simplenas
  chmod 0440 /etc/sudoers.d/simplenas
fi
if [[ $ENABLE_DOCKER -eq 1 ]] && [[ -f /etc/docker/daemon.json || -d /etc/docker ]]; then
  echo "==> Note: to let ${DOCKER_GROUP} use Docker here, set \"group\": \"${DOCKER_GROUP}\" in /etc/docker/daemon.json"
fi

systemctl reset-failed 'sssd*' 2>/dev/null || true
systemctl enable sssd >/dev/null 2>&1
systemctl restart sssd
if [[ -z "$SERVICES_LINE" ]]; then
  systemctl enable --now sssd-nss.socket sssd-pam.socket >/dev/null 2>&1 || true
fi
if systemctl is-active --quiet sssd; then
  echo "==> Done. Test with: getent passwd <username>   and   su - <username>"
else
  echo "==> sssd did not start; check: journalctl -u sssd" >&2; exit 1
fi
if sshd -T 2>/dev/null | grep -qi '^passwordauthentication no'; then
  echo "    Note: sshd on this machine refuses password logins; allow PasswordAuthentication for NAS users or use SSH keys."
fi
