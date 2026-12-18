# SimpleNAS

Leichtgewichtiges NAS für den Raspberry Pi 4/5 mit zentraler Benutzerverwaltung (OpenLDAP), Netzwerkfreigaben (SMB/NFS) mit Zugriffsrechten, USB-Laufwerk-Wizard, Software-RAID und einer Weboberfläche im Stil von ZimaOS. Ein einzelnes Go-Binary, ein systemd-Dienst, Installations- und Deinstallations-Skript.

**Deutsch** · [English](README.en.md)

## Funktionen

- **LDAP-Server (OpenLDAP)** mit Benutzer- und Gruppenverwaltung in der Web-UI. Benutzer bekommen POSIX- und Samba-Attribute, Passwörter werden für LDAP und SMB gleichzeitig gesetzt.
- **Zentrale Nutzerverzeichnisse**: jeder Benutzer erhält ein Home unter einem konfigurierbaren Ort (Standard `/srv/homes`) und eine private SMB-Freigabe `\\nas\<benutzer>`. Der Ort lässt sich samt Umzug der Verzeichnisse ändern.
- **Anmeldung mit LDAP-Konten** auf dem NAS selbst (SSH/Konsole, per Flag „Lokale Anmeldung“), auf Linux-Clients (Join-Skript) und macOS (Verzeichnisdienste) sowie in der Web-UI. Flags pro Benutzer: Administrator, **sudo**, **Docker**, lokale Anmeldung, deaktiviert.
- **Freigaben mit ACLs**: SMB für Windows/macOS/Linux, optional NFS-Export, Time-Machine-Ziel, Papierkorb, Gastzugriff. Rechte pro Benutzer und Gruppe (lesen / lesen+schreiben) werden in Samba **und** als POSIX-ACLs im Dateisystem durchgesetzt (wo das Dateisystem es kann).
- **Speicher**: lokale Verzeichnisse, USB-Laufwerke (ext2/3/4, xfs, btrfs, zfs, ntfs, exfat, vfat) und entfernte NFS/CIFS-Freigaben lassen sich einbinden und weiterfreigeben. Formatieren, Einbinden, Aushängen und sicheres Abschalten von USB-Laufwerken in der UI.
- **USB-Wizard**: Laufwerk wählen → (optional formatieren) → einbinden → Freigabe mit Rechten anlegen. Beenden der Freigabe inklusive Unmount und Abschalten des Laufwerks.
- **Software-RAID (md)** für USB-Laufwerke: Level 0, 1, 5, 6, 10, Hot-Spares, Fortschritt der Synchronisation, Stoppen und Bereinigen.
- **Dateimanager** im Browser für Freigaben und das eigene Home (hoch-/herunterladen, Ordner, umbenennen, löschen, ZIP-Download von Ordnern).
- **Docker** (`docker.io` + Compose aus den Distributionspaketen): Container-Übersicht nach Compose-Projekten, Start/Stopp/Neustart, Logs. **Compose-Dateien direkt bereitstellen**: Projektname, `compose.yaml` und optional `.env` eingeben oder hochladen; SimpleNAS prüft die Datei mit `docker compose config`, legt sie unter `/srv/compose/<name>/` ab und startet das Projekt. Solche Projekte lassen sich später bearbeiten und wieder entfernen. Alle Compose-Projekte lassen sich per Knopf und nach eigenem Zeitplan aktualisieren (`docker compose pull` und `up -d --remove-orphans` mit den Compose-Dateien aus den Container-Labels, wahlweise mit `image prune`); das Protokoll erscheint in der Oberfläche. Eine **Image-Übersicht** zeigt Größe, Alter und verwendende Container jedes Images und löscht ungenutzte einzeln oder alle auf einmal. Die Docker-Gruppe ist die LDAP-Gruppe `nas-docker`.
- **Web-UI** per HTTP und HTTPS (eigene CA, Zertifikat-Upload), Deutsch/Englisch, hell/dunkel, Dashboard mit CPU/RAM/Temperatur/Netz/Speicher und Kacheln der Plugins (etwa dem Virenscanner), Dienste-Verwaltung, Neustart/Herunterfahren.
- **Systemoptimierung**: Bluetooth, WLAN, ModemManager, CUPS, snapd, cloud-init, triggerhappy werden bei der Installation abgeschaltet (einzeln abwählbar). Steht in netplan ein WLAN (etwa vom Raspberry Pi Imager), maskiert der Installer den zugehörigen Dienst `netplan-wpa-wlan0.service`, sonst wartet jeder Start 90 s auf die abgeschaltete Schnittstelle; die netplan-Datei selbst bleibt unverändert. WLAN später wieder einschalten: die Zeile `dtoverlay=disable-wifi` aus `/boot/firmware/config.txt` entfernen, `sudo systemctl unmask netplan-wpa-wlan0.service` und `sudo /opt/simplenas/install.sh --repair --keep-wifi` (damit spätere Reparaturen WLAN anlassen) und neu starten (`uninstall.sh --restore-services` macht beides beim Deinstallieren).
- **Plugins** als eigene Prozesse: unabhängig installierbar (Upload, Katalog, CLI), mit eigenen Einstellungen, planbaren Jobs, Freigabe-Optionen (smb.conf-Fragmente), eigener Seite und eigener Kachel in der Übersicht. Go-SDK unter `pkg/pluginsdk`, Anleitung in [docs/plugins.md](docs/plugins.md).
- **Update und Upgrade** aus der Oberfläche oder per `install.sh --update`: GitHub-Releases oder Archiv-Upload, Prüfsumme, Backup vor jedem Update, Migrationen mit Schranke für Breaking Changes, Rollback.
- **Scheduler** im Dienst: Cron-Zeitpläne für Kern-Jobs (Update-Prüfung, Backup, Compose-Update) und Plugin-Jobs, mit Lauf-Historie. Die Seite *Zeitpläne* legt sie an (Vorgaben täglich/wöchentlich/monatlich oder eigener Cron-Ausdruck), schaltet sie, startet sie sofort und zeigt die Protokolle der Läufe (API `/api/v1/schedules`).

## Voraussetzungen

| | |
|---|---|
| Hardware | Raspberry Pi 5 (empfohlen, 8 GB) oder Raspberry Pi 4 (ab 2 GB; ohne ZFS) |
| Betriebssystem | Ubuntu Server 24.04 LTS arm64 (empfohlen) oder neuer (getestet mit 26.10 auf einem Pi 5), oder Raspberry Pi OS Bookworm 64-bit |
| Netzwerk | Ethernet, Internetzugang für die Paketinstallation |
| Entwicklungsrechner (optional) | Go ≥ 1.25 und Node ≥ 22.12 zum Bauen; sonst baut `install.sh` auf dem Pi |

ZFS: Unter Ubuntu ist das Kernelmodul enthalten und wird installiert. Unter Raspberry Pi OS wird ZFS nur mit `--with-zfs` per DKMS gebaut (langsam) und ist sonst in der UI ausgeblendet.

## Installation

**Variante A – auf dem Entwicklungsrechner bauen und auf den Pi kopieren (empfohlen):**

```bash
make release                     # baut web/dist und build/simplenas-linux-arm64
make deploy HOST=pi@nas.local    # rsync + sudo ./install.sh auf dem Pi
```

**Variante B – direkt auf dem Pi:**

```bash
git clone <dieses Repo> simplenas && cd simplenas
sudo ./install.sh
```

Ohne vorgebautes Binary baut `install.sh` selbst (lädt bei Bedarf die Go-Toolchain von go.dev; für das Frontend muss `npm` vorhanden sein oder `web/dist` mitkopiert werden).

Wichtige Optionen (`./install.sh --help` zeigt alle):

| Option | Bedeutung |
|---|---|
| `--domain simplenas.lan` | LDAP-Basis `dc=simplenas,dc=lan` (Standard) |
| `--netbios NAS` | Samba-Name; **nach der Installation fest** (an die Domain-SID gebunden) |
| `--workgroup WORKGROUP` | Windows-Arbeitsgruppe |
| `--admin-password …` | Passwort des Notfall-Admins `admin` (sonst generiert und am Ende ausgegeben) |
| `--home-base /srv/homes` | Ort der Home-Verzeichnisse |
| `--keep-wifi`, `--keep-bluetooth`, `--no-disable-services` | Dienste nicht abschalten |
| `--no-docker` | Docker weglassen |
| `--with-zfs`, `--no-zfs` | ZFS-Werkzeuge an/aus |
| `-y` | ohne Rückfrage |

Die Entscheidungen zu Docker, ZFS, WLAN, Bluetooth und den Diensten stehen danach in `/etc/simplenas/install-options` und gelten auch für spätere Updates und `--repair`. Nachholen lässt sich Ausgelassenes mit `sudo ./install.sh --repair` und `--with-docker`, `--with-zfs` oder `--disable-services` (schaltet auch WLAN und Bluetooth ab, außer mit `--keep-wifi` oder `--keep-bluetooth`).

Am Ende zeigt das Skript URL, Notfall-Admin-Passwort, LDAP-Basis und CA-Pfad. Das Skript ist idempotent; auf einer bestehenden Installation läuft es automatisch im Update-Modus (siehe unten). Bricht eine Neuinstallation ab, nennt die Fehlermeldung Schritt und Befehl; nach dem Beheben das Skript erneut starten. War das Programm schon installiert, läuft es dabei im Update-Modus, danach holt `--repair` das Abschalten der Dienste nach.

### Update und Upgrade

Ein **Update** ist ein neues Binary gleicher Major-Version, ein **Upgrade** enthält Migrationen mit Breaking Changes (oder einen Major-Wechsel) und verlangt eine ausdrückliche Bestätigung. Alle Wege laufen über denselben Pfad `install.sh --update`:

```bash
sudo ./install.sh --update [-y]      # bestehende Installation aktualisieren (Rückfragen entfallen)
sudo ./install.sh --upgrade [-y]     # erlaubt Breaking-Migrationen
sudo ./install.sh --rollback         # voriges Binary und Sicherung des letzten Updates zurück
sudo ./install.sh --repair           # Host-Konfiguration neu anwenden, Binary bleibt
make deploy HOST=pi@nas.local        # vom Entwicklungsrechner: rsync + install.sh (erkennt den Update-Modus)
```

Ablauf: Version vergleichen, anstehende Migrationen planen (`simplenas migrate --plan`), Sicherung anlegen (`/var/lib/simplenas/backups/`), Pakete abgleichen, Binary tauschen (`simplenas.prev` bleibt), Host-Konfiguration erneut anwenden, Migrationen ausführen, Dienst neu starten und prüfen; antwortet der Dienst nicht oder bricht das Skript nach dem Tausch aus einem anderen Grund ab, erfolgt automatisch der Rollback. In der Oberfläche unter *Einstellungen → Update & Backups*: Release prüfen (GitHub-Releases, `update:` in `config.yaml`), *Update installieren* oder *Upgrade installieren*, Archiv hochladen, Rollback, Sicherungen anlegen und herunterladen. Die Oberfläche startet dafür `install.sh` als transiente systemd-Unit und zeigt den Fortschritt aus `/var/lib/simplenas/update/status.json`. Details: [docs/architecture.md](docs/architecture.md) Abschnitt 5 und [docs/release.md](docs/release.md).

### Erste Schritte

1. `https://<ip>/` öffnen (Zertifikatswarnung einmal bestätigen oder die CA aus *Einstellungen → Web & Zertifikate* installieren). Mit `admin` und dem ausgegebenen Passwort anmelden.
2. Unter **Benutzer** einen eigenen Benutzer mit Flag *Administrator* anlegen und sich damit anmelden. Der Notfall-Admin bleibt für den Fall, dass LDAP nicht läuft.
3. **Speicher → USB-Laufwerk freigeben** oder **Freigaben → Neue Freigabe**.

### Lokale Benutzerkonten

Der Installer übernimmt die vorhandenen Login-Konten des Pi (UID 1000 bis 60000, also nicht root und keine Systemkonten) in das Verzeichnis: gleiche UID, gleiches Home, gleiche Shell und derselbe Passwort-Hash, so dass SSH-Schlüssel, Dateibesitz, sudo und die Web-Anmeldung unverändert weiter funktionieren. Wer lokal in `sudo` ist, wird NAS-Administrator mit sudo-Recht, wer in `docker` ist, kommt in `nas-docker`. Die primäre Gruppe wird wie bei allen NAS-Benutzern `nas-users`; die alte private Gruppe bleibt als Zusatzgruppe erhalten. Danach gibt es das Konto nur noch im Verzeichnis. Zwei Einschränkungen: Für SMB muss einmal ein neues Passwort in der UI gesetzt werden (aus dem Linux-Hash lässt sich kein NT-Hash ableiten), und die Anmeldung hängt ab dann an SSSD und slapd. Mit `--keep-local-users` unterbleibt die Übernahme; `sudo simplenas migrate-users --dry-run` zeigt, was passieren würde. Die ursprünglichen `passwd`/`shadow`-Zeilen liegen in `/var/lib/simplenas/local-users/`, und `uninstall.sh` legt die Konten damit wieder lokal an, mit dem Passwort von vor der Installation.

### Deinstallation

```bash
sudo ./uninstall.sh                         # Dienst, Binary, Mounts, Freigaben, Anmeldedienst aus; LDAP-Daten und Konfiguration bleiben
sudo ./uninstall.sh --purge                 # zusätzlich LDAP-Verzeichnis, Samba-Secrets, /etc/simplenas, /var/lib/simplenas
sudo ./uninstall.sh --purge --remove-packages --restore-services
sudo ./uninstall.sh --purge --delete-homes  # zusätzlich die Home-Verzeichnisse der NAS-Benutzer
```

Ohne Optionen stellt das Skript zuerst die übernommenen lokalen Konten wieder her, beendet dann alle Freigaben und hängt die SimpleNAS-Laufwerke aus (Samba und NFS werden vorher gestoppt; ein noch belegter Mount wird gemeldet und bleibt eingehängt), stoppt Samba, NFS, WS-Discovery und den LDAP-Server und nimmt die Verzeichnisanmeldung vom System (SSSD samt Passwort-Cache, `nsswitch.conf`, PAM, sudoers, SSH- und Docker-Drop-ins, CA im Trust-Store). Die NAS-Benutzer sind danach auf dem Pi nicht mehr bekannt; `install.sh` stellt sie aus dem erhaltenen Verzeichnis wieder her, ebenso Freigaben und Mounts aus `/var/lib/simplenas`.

`--remove-packages` entfernt genau die Pakete, die `install.sh` auf diesem System neu installiert hat (Liste in `/etc/simplenas/installed-packages`); Docker wird dabei nur entfernt, nicht gepurgt, weil Ubuntus `docker.io`-Purge `/var/lib/docker` mit allen Images und Volumes löscht. Vorgefundene Konfigurationsdateien (`smb.conf`, `ldap.conf`, `daemon.json`) kommen aus der Sicherung `*.simplenas-orig` zurück. Home-Verzeichnisse werden nur mit `--delete-homes` gelöscht, Daten auf Laufwerken nie.

## Plugins

Plugins sind eigenständige Programme, die der Dienst startet und überwacht und über ein versioniertes HTTP/JSON-Protokoll auf Unix-Sockets anspricht. Sie liegen unter `/opt/simplenas/plugins/<id>/`, bringen ein Manifest (`plugin.json`) mit Einstellungen, Freigabe-Optionen, Job-Arten und Navigationseintrag mit und bekommen vom Kern eine API für Freigaben, Mounts, Pakete, systemd-Units und Zeitpläne. Installation in der Oberfläche unter **Plugins** (Archiv hochladen oder aus dem Katalog `update.plugin_catalog`) oder per CLI:

```bash
sudo simplenas plugin install simplenas-plugin-example_0.1.0_linux-arm64.tar.gz --sha256 <hex>
sudo simplenas plugin enable example
sudo simplenas plugin list
sudo simplenas plugin uninstall example --purge
```

Plugins laufen wie der Kern als root. Mitgeliefert ist **Cloud-Sync** ([plugins/cloud-sync](plugins/cloud-sync)): Freigaben und Ordner werden über rclone mit S3-kompatiblen Diensten, Backblaze B2, Azure Blob, WebDAV/Nextcloud, SFTP, FTP, SMB, Google Drive, OneDrive, Dropbox, pCloud, Box, MEGA, verschlüsselten Remotes und jedem weiteren rclone-Backend synchronisiert (NAS → Cloud, Cloud → NAS oder beidseitig; Spiegeln oder Kopieren; manuell, als Probelauf oder nach Zeitplan, mit Sicherheitsstopp bei leerer Quelle). Ebenfalls mitgeliefert ist **ClamAV** ([plugins/clamav](plugins/clamav)): Zugriffsschutz je Freigabe (über Sambas `vfs_virusfilter` oder, wo Samba 4.23/4.24 das Modul unbrauchbar macht, über die Kernel-Überwachung fanotify), geplante und manuelle Scans, Signatur-Updates nach Zeitplan und eine Quarantäne mit Wiederherstellen; der Zustand steht auch als Kachel in der Übersicht. Compose-Updates per Knopf und Zeitplan sind Teil des Kerns. Das Referenz-Plugin liegt unter [plugins/example](plugins/example); wie man ein Plugin schreibt, steht in [docs/plugins.md](docs/plugins.md).

## Clients anbinden

- **Windows**: Explorer → *Netzlaufwerk verbinden* → `\\nas\<Freigabe>`, Anmeldung mit NAS-Benutzer. Ein Domänenbeitritt ist nicht möglich (kein Active Directory); Windows-Rechner nutzen die LDAP-Konten über SMB.
- **macOS**: Finder ⌘K → `smb://nas.local/<Freigabe>`. Time Machine: Freigabe mit Option *Time-Machine-Ziel* anlegen, sie erscheint automatisch in den Time-Machine-Einstellungen. Anmeldung am Mac mit LDAP-Konten: CA-Zertifikat in den Schlüsselbund, dann *Verzeichnisdienste → LDAPv3* mit SSL, Server `nas.local`, Suchbasis wie in der UI angezeigt.
- **Linux**: In der UI unter *Einstellungen → Clients* das vorbefüllte Join-Skript laden und mit `sudo bash join-simplenas.sh --sudo` ausführen (`--sudo` erlaubt der Gruppe `nas-sudo` sudo auf dem Client). Es installiert SSSD, hinterlegt die NAS-CA, richtet LDAPS ein und legt Home-Verzeichnisse beim ersten Login unter `/home` an; anmelden dürfen nur Konten mit *Lokale Anmeldung*, dieselbe Regel wie auf dem NAS. Getestet mit Ubuntu 24.04; Fedora/RHEL werden über `dnf`/`authselect` unterstützt. Ohne UI: `clients/join-linux.sh` `--server nas.local --base-dn dc=… --ca-file ca.crt`.
- **NFS**: Export pro Freigabe aktivieren; Clients mounten `nas:/pfad`. Benutzer-IDs stimmen überein, wenn der Client ebenfalls gegen das LDAP läuft.

## Architektur

Die ausführliche Beschreibung (Komponenten, Dateilayout, Plugin-Protokoll, Update/Upgrade, Scheduler, Teststrategie) steht in [docs/architecture.md](docs/architecture.md).

```
┌───────────── Web-UI (Vue 3, de/en) ─────────────┐
│  Dashboard · Benutzer · Freigaben · Speicher     │
│  Dateien · Docker · Plugins · Einstellungen     │
└───────────────┬────────────── HTTPS/HTTP ───────┘
                │ JSON-API /api/v1   /plugins/<id>/ui
┌───────────────▼─────────────────────────────────┐
│  simplenas (Go, läuft als root, systemd)        │
│  ldap · samba · nfs · shares · storage · raid   │
│  files · docker · tls · auth · scheduler        │
│  migrate · backup · update · plugins            │
└──┬────────┬─────────┬──────────┬────────┬───┬───┘
   │        │         │          │        │   │ unix:/run/simplenas/*.sock
 slapd   smbd/nmbd  nfs-server  systemd  dockerd │
 (LDAPS)  (ldapsam)  (exports.d) (.mount) (socket) ▼
   ▲                                   Plugin-Prozesse (/opt/simplenas/plugins)
 sssd (NSS/PAM auf dem Pi und auf Linux-Clients)
```

- **Verzeichnis**: `ou=users` und `ou=groups` unter der Basis-DN. Benutzer: `inetOrgPerson` + `posixAccount` + `shadowAccount` + `sambaSamAccount`; Gruppen: `posixGroup` + `sambaGroupMapping`. Eingebaute Gruppen: `nas-users` (alle, Domain Users), `nas-admins` (Web-UI-Admin, Domain Admins), `nas-sudo`, `nas-docker`. Samba nutzt das Verzeichnis als `passdb backend = ldapsam` über LDAPS; slapd erzwingt Verschlüsselung (`ssf=128`), Passwort-Hashes sind nur für den Admin-DN lesbar.
- **Identitäten auf dem Pi**: SSSD liefert LDAP-Benutzer/Gruppen an NSS/PAM. `%nas-sudo` steht in `/etc/sudoers.d/simplenas`; dockerd nutzt `"group": "nas-docker"`.
- **Freigaben**: Definitionen liegen in `/var/lib/simplenas/shares.json`; daraus werden `/etc/samba/smb.conf` (per `testparm` geprüft) und `/etc/exports.d/simplenas.exports` erzeugt. Pro Freigabe werden Besitzer `root:root`, Modus `2770` und `setfacl`-Einträge (Zugriffs- und Default-ACLs) gesetzt; nur die in der Freigabe genannten Benutzer und Gruppen erhalten Rechte, die Eigentümergruppe keine. Auf FAT/exFAT/NTFS entfallen die POSIX-ACLs und Samba erzwingt die Rechte allein (dort haben lokal angemeldete Mitglieder von `nas-users` Dateisystemzugriff).
- **Mounts**: `/var/lib/simplenas/mounts.json`; jeder Mount ist eine systemd-`.mount`-Unit (per UUID), NFS/CIFS zusätzlich als `.automount`. CIFS-Zugangsdaten liegen unter `/etc/simplenas/credentials/` (0600). ZFS-Pools werden über `zpool`/`zfs` verwaltet.
- **RAID**: `mdadm --create` mit Metadaten 1.2 und internem Bitmap; Arrays werden in einem markierten Block in `/etc/mdadm/mdadm.conf` gepflegt.
- **TLS**: eigene CA unter `/etc/simplenas/tls/`; Web-UI (`server.crt`) und slapd (`ldap.crt`, Kopie unter `/etc/ldap/ssl/`) haben getrennte Zertifikate mit allen Hostnamen/IPs. Hochgeladene eigene Zertifikate betreffen nur die Web-UI; der Dienst erneuert die selbst ausgestellten Zertifikate automatisch 30 Tage vor Ablauf.
- **Web-Sitzungen**: Cookie (HttpOnly, SameSite=Strict) plus CSRF-Header, Login-Ratenbegrenzung, lokaler Notfall-Admin mit bcrypt-Hash in `config.yaml`.
- **Plugins**: Kindprozesse des Dienstes mit Protokoll v1 auf `/run/simplenas/plugins/<id>.sock`, Kern-API für Plugins auf `/run/simplenas/core.sock` (Token je Start). Freigabe-Optionen landen in `shares.json` unter `plugins.<id>` und werden beim Rendern als geprüfte smb.conf-Zeilen eingefügt (`vfs objects` wird gemischt, Kern-Schlüssel sind geschützt). Plugin-Zustand in `/var/lib/simplenas/plugins.json`, Einstellungen in `plugins/<id>/settings.json`.
- **Versionen und Migrationen**: Semver-Tags im Binary (`simplenas version`), Migrations-Ledger `/var/lib/simplenas/schema.json`; nicht-breaking Migrationen laufen beim Start automatisch, breaking nur mit `--upgrade`.
- **Scheduler**: Zeitpläne in `schedules.json`, Lauf-Historie unter `runs/`; Kern-Jobs `core.update-check`, `core.backup`, `core.prune-backups`, `core.compose-update`, Plugin-Jobs `plugin.<id>.<kind>`.

Wichtige Pfade: `/opt/simplenas/` (Programm, Plugin-Pakete und Kopien von `install.sh`/`uninstall.sh`; `/usr/local/bin/simplenas` ist ein Link darauf, Installationen bis v0.3.3 ziehen beim nächsten Update automatisch dorthin um), `/etc/simplenas/config.yaml` (Konfiguration), `/etc/simplenas/ldap.secret` (LDAP-Admin-Passwort), `/var/lib/simplenas/` (Freigaben, Mounts, Plugins, Zeitpläne, Backups), `/srv/compose/` (in der Oberfläche bereitgestellte Compose-Projekte, `docker.compose_dir`), `/var/log/simplenas-install.log`, `journalctl -u simplenas`.

## Entwicklung

```bash
make test        # Go-Tests + Frontend-Typecheck + Frontend-Unit-Tests (vitest)
make lint        # gofmt, go vet, bash -n und shellcheck für die Skripte
make web         # Frontend bauen (web/dist)
make backend     # natives Binary für diese Maschine
make release     # Pi-Binary und Release-Archiv build/simplenas_<version>_linux-arm64.tar.gz (+ SHA256SUMS)
make plugin-example   # Beispiel-Plugin als Paket build/simplenas-plugin-example_<version>_linux-arm64.tar.gz (+ .sha256)
make plugin-cloud-sync # Cloud-Sync-Plugin (rclone) ebenso
make plugin-clamav    # ClamAV-Plugin ebenso; make plugins baut alle (Version: Variable Version in plugins/<id>/main.go)
make mock        # gebautes Frontend mit Mock-API unter http://localhost:8080 (Login: admin / beliebig)
cd web && VITE_API_TARGET=http://localhost:8080 npm run dev   # Hot-Reload gegen Mock oder echten Pi
```

CLI des Binaries: `simplenas serve | init | render | certs | hash-password | migrate-users | migrate | backup | update | plugin | schedule | version`.

Tests ohne Pi: Loop-Devices (`losetup`) werden mit `SIMPLENAS_SHOW_LOOP=1` in der Laufwerksliste angezeigt, damit Formatieren, Mounts und RAID in einer VM geprüft werden können.

## Sicherheitshinweise

- Das LDAP-Verzeichnis (Benutzer, Gruppen, keine Passwort-Hashes) ist im LAN anonym lesbar, damit Clients ohne Bind-Konto funktionieren. Passwörter werden nur verschlüsselt (LDAPS/StartTLS) übertragen.
- „Deaktiviert“ sperrt SMB, die Web-UI und die PAM-Anmeldung über SSSD (Zugriffsfilter auf die Login-Shell). Ein direkter LDAP-Bind mit dem alten Passwort bleibt technisch möglich.
- Der Installer erlaubt in sshd Passwort-Anmeldungen (`/etc/ssh/sshd_config.d/10-simplenas.conf`), weil Verzeichnisbenutzer sich mit ihrem LDAP-Passwort per SSH anmelden sollen; Ubuntu-Cloud-Images schalten das sonst ab. Wer nur Schlüssel will, löscht die Datei und lädt sshd neu.
- Die Uhr: Ein Pi hat keine gepufferte RTC. Der Installer stellt sie vor dem ersten `apt` per chrony/timesyncd, sonst scheitert die Paketsignaturprüfung an „not live until …“. Im Betrieb hält der Dienst `/var/lib/systemd/timesync/clock` aktuell, damit der Pi nach einem Neustart mit der zuletzt bekannten Zeit startet und nicht Monate in der Vergangenheit, bis NTP antwortet.
- Web-Administratoren (`nas-admins`) verwalten Freigaben, Laufwerke und Dienste; sie bekommen dadurch keine Shell-Rechte, aber effektiv weitreichenden Zugriff auf Daten.
- Der Dateimanager liefert nur Bilder, Audio/Video, PDF und Text direkt im Browser aus; alles andere wird als Download ausgeliefert, damit hochgeladene HTML-Dateien nicht im Kontext der Oberfläche laufen.

## Bekannte Grenzen

- Kein Active Directory: Windows-Rechner können keinen Domänenbeitritt machen; LDAP-Konten werden dort nur für SMB verwendet.
- Der NetBIOS-Name ist nach der Installation fest (Samba-Domain-SID). Für einen anderen Namen `uninstall.sh --purge` und neu installieren.
- Der Dateimanager prüft Rechte auf Freigabe-Ebene (lesen/schreiben), nicht pro Datei.
- LUKS-Verschlüsselung und Quotas sind nicht enthalten.

---

## Lizenz

SimpleNAS steht unter der [MIT-Lizenz](LICENSE). Plugins sind eigene Programme, die über das dokumentierte Protokoll angebunden werden, und können jede Lizenz tragen.
