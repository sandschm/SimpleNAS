# SimpleNAS

A lightweight NAS for the Raspberry Pi 4/5 with central user management (OpenLDAP), network shares (SMB/NFS) with access rights, a USB drive wizard, software RAID and a web interface in the style of ZimaOS. One Go binary, one systemd service, an install script and an uninstall script.

[Deutsch](README.md) · **English**

## Features

- **LDAP server (OpenLDAP)** with user and group management in the web UI. Users get POSIX and Samba attributes; a password is set for LDAP and SMB at the same time.
- **Central home directories**: every user gets a home directory below a configurable location (default `/srv/homes`) and a private SMB share `\\nas\<user>`. The location can be changed, and the directories move with it.
- **Sign-in with LDAP accounts** on the NAS itself (SSH/console, with the "local login" flag), on Linux clients (join script), on macOS (Directory Utility) and in the web UI. Flags per user: administrator, **sudo**, **Docker**, local login, disabled.
- **Shares with ACLs**: SMB for Windows/macOS/Linux, optional NFS export, Time Machine target, recycle bin, guest access. Rights per user and group (read / read+write) are enforced by Samba **and** as POSIX ACLs in the file system (where the file system supports them).
- **Storage**: local directories, USB drives (ext2/3/4, xfs, btrfs, zfs, ntfs, exfat, vfat) and remote NFS/CIFS shares can be mounted and shared again. Formatting, mounting, unmounting and safely powering off USB drives from the UI.
- **USB wizard**: pick a drive → (optionally format it) → mount it → create a share with rights. Ending the share also unmounts the drive and powers it off.
- **Software RAID (md)** for USB drives: levels 0, 1, 5, 6, 10, hot spares, sync progress, stopping and cleaning up.
- **File manager** in the browser for shares and your own home directory (upload/download, folders, rename, delete, ZIP download of folders).
- **Docker** (`docker.io` + Compose from the distribution packages): containers grouped by compose project, start/stop/restart, logs. **Deploy compose files directly**: enter or upload a project name, a `compose.yaml` and optionally a `.env`; SimpleNAS checks the file with `docker compose config`, stores it in `/srv/compose/<name>/` and starts the project. Such projects can be edited and removed later. Every compose project can be updated with a button and on its own schedule (`docker compose pull` and `up -d --remove-orphans` with the compose files from the container labels, optionally with `image prune`); the log appears in the UI. An **image overview** shows size, age and the containers using each image, and deletes unused images one by one or all at once. The Docker group is the LDAP group `nas-docker`.
- **Web UI** over HTTP and HTTPS (own CA, certificate upload), German/English, light/dark, a dashboard with CPU/RAM/temperature/network/storage and tiles of the plugins (such as the virus scanner), service management, reboot/shutdown.
- **System tuning**: Bluetooth, Wi-Fi, ModemManager, CUPS, snapd, cloud-init and triggerhappy are switched off during installation (each one can be kept). If netplan contains a Wi-Fi network (for example from Raspberry Pi Imager), the installer masks its unit `netplan-wpa-wlan0.service`, otherwise every boot waits 90 s for the switched-off interface; the netplan file itself stays unchanged. To switch Wi-Fi on again later: remove the line `dtoverlay=disable-wifi` from `/boot/firmware/config.txt`, run `sudo systemctl unmask netplan-wpa-wlan0.service` and `sudo /opt/simplenas/install.sh --repair --keep-wifi` (so that later repairs leave Wi-Fi on) and reboot (`uninstall.sh --restore-services` does both when uninstalling).
- **Plugins** as separate processes: installed independently (upload, catalog, CLI), with their own settings, schedulable jobs, share options (smb.conf fragments), their own page and their own tile on the dashboard. Go SDK in `pkg/pluginsdk`, guide in [docs/plugins.md](docs/plugins.md) (German).
- **Update and upgrade** from the UI or with `install.sh --update`: GitHub releases or an uploaded archive, checksum, a backup before every update, migrations with a gate for breaking changes, rollback.
- **Scheduler** inside the service: cron schedules for core jobs (update check, backup, compose update) and plugin jobs, with a run history. The *Schedules* page creates them (presets daily/weekly/monthly or your own cron expression), switches them on and off, runs them at once and shows the logs of the runs (API `/api/v1/schedules`).

## Requirements

| | |
|---|---|
| Hardware | Raspberry Pi 5 (recommended, 8 GB) or Raspberry Pi 4 (2 GB or more; without ZFS) |
| Operating system | Ubuntu Server 24.04 LTS arm64 (recommended) or newer (tested with 26.10 on a Pi 5), or Raspberry Pi OS Bookworm 64-bit |
| Network | Ethernet, internet access for installing packages |
| Development machine (optional) | Go ≥ 1.25 and Node ≥ 22.12 for building; otherwise `install.sh` builds on the Pi |

ZFS: on Ubuntu the kernel module is included and gets installed. On Raspberry Pi OS, ZFS is only built with `--with-zfs` through DKMS (slow) and is hidden in the UI otherwise.

## Installation

**Option A – build on the development machine and copy to the Pi (recommended):**

```bash
make release                     # builds web/dist and build/simplenas-linux-arm64
make deploy HOST=pi@nas.local    # rsync + sudo ./install.sh on the Pi
```

**Option B – directly on the Pi:**

```bash
git clone <this repository> simplenas && cd simplenas
sudo ./install.sh
```

Without a prebuilt binary, `install.sh` builds one itself (it downloads the Go toolchain from go.dev if needed; for the frontend, `npm` must be installed or `web/dist` must be copied along).

Important options (`./install.sh --help` shows all of them):

| Option | Meaning |
|---|---|
| `--domain simplenas.lan` | LDAP base `dc=simplenas,dc=lan` (default) |
| `--netbios NAS` | Samba name; **fixed after the installation** (tied to the domain SID) |
| `--workgroup WORKGROUP` | Windows workgroup |
| `--admin-password …` | password of the emergency admin `admin` (generated and printed at the end otherwise) |
| `--home-base /srv/homes` | location of the home directories |
| `--keep-wifi`, `--keep-bluetooth`, `--no-disable-services` | do not switch services off |
| `--no-docker` | leave Docker out |
| `--with-zfs`, `--no-zfs` | ZFS tools on/off |
| `-y` | no questions |

The choices on Docker, ZFS, Wi-Fi, Bluetooth and the services are kept in `/etc/simplenas/install-options` and apply to later updates and `--repair` as well. To catch up on something left out, run `sudo ./install.sh --repair` with `--with-docker`, `--with-zfs` or `--disable-services` (which also switches Wi-Fi and Bluetooth off, unless `--keep-wifi` or `--keep-bluetooth` is given).

At the end the script shows the URL, the emergency admin password, the LDAP base and the path of the CA. The script is idempotent; on an existing installation it runs in update mode automatically (see below). When a fresh installation stops with an error, the message names the step and the command; fix the cause and start the script again. If the program was already installed by then, it runs in update mode, and `--repair` afterwards catches up on switching services off.

### Update and upgrade

An **update** is a new binary of the same major version; an **upgrade** contains migrations with breaking changes (or a new major version) and needs an explicit confirmation. Every way goes through the same path, `install.sh --update`:

```bash
sudo ./install.sh --update [-y]      # update an existing installation (-y: no questions)
sudo ./install.sh --upgrade [-y]     # allows breaking migrations
sudo ./install.sh --rollback         # previous binary and the backup of the last update back
sudo ./install.sh --repair           # apply the host configuration again, the binary stays
make deploy HOST=pi@nas.local        # from the development machine: rsync + install.sh (detects update mode)
```

Sequence: compare versions, plan pending migrations (`simplenas migrate --plan`), create a backup (`/var/lib/simplenas/backups/`), reconcile packages, swap the binary (`simplenas.prev` is kept), apply the host configuration again, run the migrations, restart the service and check it; if the service does not answer, or the script stops for any other reason after the swap, the rollback happens automatically. In the UI under *Settings → Update & backups*: check for a release (GitHub releases, `update:` in `config.yaml`), *Install update* or *Install upgrade*, upload an archive, roll back, create and download backups. The UI runs `install.sh` as a transient systemd unit for this and shows the progress from `/var/lib/simplenas/update/status.json`. Details: [docs/architecture.md](docs/architecture.md) section 5 and [docs/release.md](docs/release.md) (both German).

### First steps

1. Open `https://<ip>/` (accept the certificate warning once, or install the CA from *Settings → Web & certificates*). Sign in with `admin` and the printed password.
2. Under **Users**, create your own user with the *Administrator* flag and sign in with it. The emergency admin stays for the case that LDAP is not running.
3. **Storage → Share USB drive** or **Shares → New share**.

### Local user accounts

The installer moves the existing login accounts of the Pi (UID 1000 to 60000, so neither root nor system accounts) into the directory: same UID, same home, same shell and the same password hash, so that SSH keys, file ownership, sudo and the web sign-in keep working unchanged. Whoever is in `sudo` locally becomes a NAS administrator with sudo rights; whoever is in `docker` joins `nas-docker`. As for every NAS user, the primary group becomes `nas-users`; the old private group stays as a supplementary group. Afterwards the account exists only in the directory. Two limitations: for SMB a new password has to be set once in the UI (no NT hash can be derived from the Linux hash), and from then on sign-in depends on SSSD and slapd. `--keep-local-users` skips the move; `sudo simplenas migrate-users --dry-run` shows what would happen. The original `passwd`/`shadow` lines are kept in `/var/lib/simplenas/local-users/`, and `uninstall.sh` uses them to create the accounts locally again, with the password from before the installation.

### Uninstalling

```bash
sudo ./uninstall.sh                         # service, binary, mounts, shares, sign-in service off; LDAP data and configuration stay
sudo ./uninstall.sh --purge                 # also the LDAP directory, Samba secrets, /etc/simplenas, /var/lib/simplenas
sudo ./uninstall.sh --purge --remove-packages --restore-services
sudo ./uninstall.sh --purge --delete-homes  # also the home directories of the NAS users
```

Without options the script first restores the moved local accounts, then ends all shares and unmounts the SimpleNAS drives (Samba and NFS are stopped first; a mount still in use is reported and stays mounted), stops Samba, NFS, WS-Discovery and the LDAP server and takes the directory sign-in off the system (SSSD with its password cache, `nsswitch.conf`, PAM, sudoers, SSH and Docker drop-ins, the CA in the trust store). The NAS users are then unknown on the Pi; `install.sh` restores them from the preserved directory, as well as shares and mounts from `/var/lib/simplenas`.

`--remove-packages` removes exactly the packages that `install.sh` newly installed on this system (list in `/etc/simplenas/installed-packages`); Docker is only removed, not purged, because Ubuntu's `docker.io` purge deletes `/var/lib/docker` with all images and volumes. Configuration files found before the installation (`smb.conf`, `ldap.conf`, `daemon.json`) come back from the `*.simplenas-orig` backup. Home directories are only deleted with `--delete-homes`, data on drives never.

## Plugins

Plugins are separate programs that the service starts and supervises and talks to through a versioned HTTP/JSON protocol over Unix sockets. They live in `/opt/simplenas/plugins/<id>/`, bring a manifest (`plugin.json`) with settings, share options, job kinds and a navigation entry, and get an API from the core for shares, mounts, packages, systemd units and schedules. Install them in the UI under **Plugins** (upload an archive or pick one from the catalog `update.plugin_catalog`) or with the CLI:

```bash
sudo simplenas plugin install simplenas-plugin-example_0.1.0_linux-arm64.tar.gz --sha256 <hex>
sudo simplenas plugin enable example
sudo simplenas plugin list
sudo simplenas plugin uninstall example --purge
```

Like the core, plugins run as root. **Cloud-Sync** is included ([plugins/cloud-sync](plugins/cloud-sync)): shares and folders are synchronised through rclone with S3-compatible services, Backblaze B2, Azure Blob, WebDAV/Nextcloud, SFTP, FTP, SMB, Google Drive, OneDrive, Dropbox, pCloud, Box, MEGA, encrypted remotes and every other rclone backend (NAS → cloud, cloud → NAS or both ways; mirror or copy; manually, as a dry run or on a schedule, with a safety stop when the source is empty). **ClamAV** is included as well ([plugins/clamav](plugins/clamav)): on-access protection per share (through Samba's `vfs_virusfilter` or, where Samba 4.23/4.24 breaks that module, through the kernel's fanotify monitoring), scheduled and manual scans, signature updates on a schedule and a quarantine with restore; its state also shows as a tile on the dashboard. Compose updates by button and schedule are part of the core. The reference plugin is in [plugins/example](plugins/example); how to write a plugin is described in [docs/plugins.md](docs/plugins.md) (German).

## Connecting clients

- **Windows**: Explorer → *Map network drive* → `\\nas\<share>`, sign in with a NAS user. Joining a domain is not possible (no Active Directory); Windows computers use the LDAP accounts through SMB.
- **macOS**: Finder ⌘K → `smb://nas.local/<share>`. Time Machine: create a share with the *Time Machine target* option; it shows up in the Time Machine settings by itself. Signing in to the Mac with LDAP accounts: put the CA certificate into the keychain, then *Directory Utility → LDAPv3* with SSL, server `nas.local`, search base as shown in the UI.
- **Linux**: in the UI under *Settings → Clients*, download the prefilled join script and run it with `sudo bash join-simplenas.sh --sudo` (`--sudo` lets the group `nas-sudo` use sudo on the client). It installs SSSD, stores the NAS CA, sets up LDAPS and creates home directories under `/home` at the first login; only accounts with *local login* may sign in, the same rule as on the NAS. Tested with Ubuntu 24.04; Fedora/RHEL are supported through `dnf`/`authselect`. Without the UI: `clients/join-linux.sh` `--server nas.local --base-dn dc=… --ca-file ca.crt`.
- **NFS**: enable the export per share; clients mount `nas:/path`. User IDs match when the client also uses the LDAP directory.

## Architecture

The detailed description (components, file layout, plugin protocol, update/upgrade, scheduler, test strategy) is in [docs/architecture.md](docs/architecture.md) (German).

```
┌───────────── Web UI (Vue 3, de/en) ─────────────┐
│  Dashboard · Users · Shares · Storage           │
│  Files · Docker · Plugins · Settings            │
└───────────────┬────────────── HTTPS/HTTP ───────┘
                │ JSON API /api/v1   /plugins/<id>/ui
┌───────────────▼─────────────────────────────────┐
│  simplenas (Go, runs as root, systemd)          │
│  ldap · samba · nfs · shares · storage · raid   │
│  files · docker · tls · auth · scheduler        │
│  migrate · backup · update · plugins            │
└──┬────────┬─────────┬──────────┬────────┬───┬───┘
   │        │         │          │        │   │ unix:/run/simplenas/*.sock
 slapd   smbd/nmbd  nfs-server  systemd  dockerd │
 (LDAPS)  (ldapsam)  (exports.d) (.mount) (socket) ▼
   ▲                                   plugin processes (/opt/simplenas/plugins)
 sssd (NSS/PAM on the Pi and on Linux clients)
```

- **Directory**: `ou=users` and `ou=groups` below the base DN. Users: `inetOrgPerson` + `posixAccount` + `shadowAccount` + `sambaSamAccount`; groups: `posixGroup` + `sambaGroupMapping`. Built-in groups: `nas-users` (everyone, Domain Users), `nas-admins` (web UI admins, Domain Admins), `nas-sudo`, `nas-docker`. Samba uses the directory as `passdb backend = ldapsam` over LDAPS; slapd enforces encryption (`ssf=128`), and password hashes are readable only by the admin DN.
- **Identities on the Pi**: SSSD provides LDAP users and groups to NSS/PAM. `%nas-sudo` is in `/etc/sudoers.d/simplenas`; dockerd uses `"group": "nas-docker"`.
- **Shares**: the definitions are in `/var/lib/simplenas/shares.json`; `/etc/samba/smb.conf` (checked with `testparm`) and `/etc/exports.d/simplenas.exports` are generated from them. Each share gets owner `root:root`, mode `2770` and `setfacl` entries (access and default ACLs); only the users and groups named in the share get rights, the owning group gets none. On FAT/exFAT/NTFS there are no POSIX ACLs and Samba alone enforces the rights (there, locally signed-in members of `nas-users` have file system access).
- **Mounts**: `/var/lib/simplenas/mounts.json`; every mount is a systemd `.mount` unit (by UUID), NFS/CIFS additionally an `.automount`. CIFS credentials are stored in `/etc/simplenas/credentials/` (0600). ZFS pools are managed with `zpool`/`zfs`.
- **RAID**: `mdadm --create` with metadata 1.2 and an internal bitmap; arrays are kept in a marked block in `/etc/mdadm/mdadm.conf`.
- **TLS**: own CA in `/etc/simplenas/tls/`; the web UI (`server.crt`) and slapd (`ldap.crt`, copied to `/etc/ldap/ssl/`) have separate certificates with all host names and IPs. Uploaded certificates apply to the web UI only; the service renews its self-issued certificates automatically 30 days before they expire.
- **Web sessions**: cookie (HttpOnly, SameSite=Strict) plus CSRF header, login rate limit, local emergency admin with a bcrypt hash in `config.yaml`.
- **Plugins**: child processes of the service speaking protocol v1 on `/run/simplenas/plugins/<id>.sock`, core API for plugins on `/run/simplenas/core.sock` (a token per start). Share options are stored in `shares.json` under `plugins.<id>` and inserted as checked smb.conf lines when rendering (`vfs objects` is merged, core keys are protected). Plugin state in `/var/lib/simplenas/plugins.json`, settings in `plugins/<id>/settings.json`.
- **Versions and migrations**: semver tags in the binary (`simplenas version`), migration ledger `/var/lib/simplenas/schema.json`; non-breaking migrations run automatically at start, breaking ones only with `--upgrade`.
- **Scheduler**: schedules in `schedules.json`, run history in `runs/`; core jobs `core.update-check`, `core.backup`, `core.prune-backups`, `core.compose-update`, plugin jobs `plugin.<id>.<kind>`.

Important paths: `/opt/simplenas/` (program, plugin packages and copies of `install.sh`/`uninstall.sh`; `/usr/local/bin/simplenas` is a link to it, installations up to v0.3.3 move there with the next update), `/etc/simplenas/config.yaml` (configuration), `/etc/simplenas/ldap.secret` (LDAP admin password), `/var/lib/simplenas/` (shares, mounts, plugins, schedules, backups), `/srv/compose/` (compose projects deployed from the UI, `docker.compose_dir`), `/var/log/simplenas-install.log`, `journalctl -u simplenas`.

## Development

```bash
make test        # Go tests + frontend type check + frontend unit tests (vitest)
make lint        # gofmt, go vet, bash -n and shellcheck for the scripts
make web         # build the frontend (web/dist)
make backend     # native binary for this machine
make release     # Pi binary and release archive build/simplenas_<version>_linux-arm64.tar.gz (+ SHA256SUMS)
make plugin-example   # example plugin as a package build/simplenas-plugin-example_<version>_linux-arm64.tar.gz (+ .sha256)
make plugin-cloud-sync # Cloud-Sync plugin (rclone), the same way
make plugin-clamav    # ClamAV plugin, the same way; make plugins builds all (version: variable Version in plugins/<id>/main.go)
make mock        # built frontend with a mock API at http://localhost:8080 (sign-in: admin / anything)
cd web && VITE_API_TARGET=http://localhost:8080 npm run dev   # hot reload against the mock or a real Pi
```

CLI of the binary: `simplenas serve | init | render | certs | hash-password | migrate-users | migrate | backup | update | plugin | schedule | version`.

Testing without a Pi: with `SIMPLENAS_SHOW_LOOP=1`, loop devices (`losetup`) appear in the drive list, so formatting, mounts and RAID can be tried in a VM.

## Security notes

- The LDAP directory (users, groups, no password hashes) can be read anonymously in the LAN, so that clients work without a bind account. Passwords are only sent encrypted (LDAPS/StartTLS).
- "Disabled" blocks SMB, the web UI and PAM sign-in through SSSD (access filter on the login shell). A direct LDAP bind with the old password remains technically possible.
- The installer allows password logins in sshd (`/etc/ssh/sshd_config.d/10-simplenas.conf`), because directory users are meant to sign in over SSH with their LDAP password; Ubuntu cloud images switch that off otherwise. If you want keys only, delete the file and reload sshd.
- The clock: a Pi has no battery-backed RTC. The installer sets the time through chrony/timesyncd before the first `apt`, otherwise the package signature check fails with "not live until …". While running, the service keeps `/var/lib/systemd/timesync/clock` current, so that after a reboot the Pi starts with the last known time instead of months in the past until NTP answers.
- Web administrators (`nas-admins`) manage shares, drives and services; that gives them no shell rights, but effectively far-reaching access to data.
- The file manager serves only images, audio/video, PDF and text directly in the browser; everything else is delivered as a download, so that uploaded HTML files do not run in the context of the UI.

## Known limitations

- No Active Directory: Windows computers cannot join a domain; LDAP accounts are only used for SMB there.
- The NetBIOS name is fixed after the installation (Samba domain SID). For another name, run `uninstall.sh --purge` and install again.
- The file manager checks rights per share (read/write), not per file.
- LUKS encryption and quotas are not included.

---

## License

SimpleNAS is licensed under the [MIT License](LICENSE). Plugins are separate programs connected through the documented protocol and may carry any license.
