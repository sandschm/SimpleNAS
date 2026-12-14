# Testing SimpleNAS without (or before) a Raspberry Pi

## Unit tests and type check

```bash
make test
```

## Frontend against the mock API

```bash
make web && make mock            # http://localhost:8080, login admin / <anything>
cd web && VITE_API_TARGET=http://localhost:8080 npm run dev
```

## Full stack in an arm64 Ubuntu VM

Any Ubuntu Server 24.04 arm64 VM (UTM, Multipass, Parallels) works. Copy the repository in and run `sudo ./install.sh -y --no-disable-services`.

Fake disks for the storage/RAID features:

```bash
for i in 1 2 3; do truncate -s 2G /var/tmp/disk$i.img; losetup -fP /var/tmp/disk$i.img; done
sudo systemctl edit simplenas   # add: [Service] Environment=SIMPLENAS_SHOW_LOOP=1
sudo systemctl restart simplenas
```

Loop devices then appear under *Storage → Drives* and can be formatted, mounted, combined into RAID arrays and shared.

## On the Pi

```bash
journalctl -u simplenas -f                  # daemon log
sudo testparm -s                            # validate smb.conf
getent passwd <user>; id <user>             # SSSD resolution
smbclient -L localhost -U <user>            # SMB login with an LDAP user
ldapsearch -x -H ldaps://localhost -b dc=simplenas,dc=lan '(uid=*)' uid
cat /proc/mdstat; sudo mdadm --detail /dev/md127
```

## Praxistest auf echter Hardware (2026-12-13)

Gerät: Raspberry Pi 5 (16 GB), Ubuntu Server 26.10 arm64, per USB-Ethernet an der Internetfreigabe eines Mac (192.168.2.0/24).

Geprüft und bestanden:

- `install.sh -y` komplett (Pakete, slapd mit Samba-Schema und TLS, `simplenas init`, SSSD, Samba, NFS, Avahi, wsdd-server, Docker, systemd-Dienst, Abschalten von ModemManager/wpa_supplicant/snapd/cloud-init, WLAN/Bluetooth-Overlays). Wiederholte Läufe sind idempotent.
- Web-UI über HTTPS mit eigener CA, HTTP-Weiterleitung, Sicherheits-Header, Login als Notfall-Admin und als LDAP-Admin, alle Seiten mit echten Daten.
- Benutzer über die API/UI anlegen: `id`/`getent` über SSSD, Home-Verzeichnis 0700 mit Skeleton, Samba-Konto mit SID (`pdbedit`), Gruppen `nas-users`/`nas-sudo`/`nas-docker`/`nas-admins`.
- SSH-Anmeldung eines LDAP-Benutzers mit Passwort (PAM/SSSD), `sudo` über `nas-sudo` (sudo-rs), `docker ps`/`docker run` über `nas-docker`; Benutzer ohne lokale Anmeldung wird abgewiesen.
- Freigabe mit ACL (Benutzer rw, Gruppe ro): SMB-Zugriff mit `smbclient`, Rechtevererbung (Default-ACL, Dateien 0660, Ordner 2770), NFS-Export und -Mount mit denselben Rechten, fremde Home-Freigabe wird verweigert.
- Reboot: systemd-networkd, alle Dienste, Docker-Socket-Gruppe, Zeitsynchronisation, SSSD-Auflösung, Web-UI.

- USB-Wizard mit einem 58-GB-Stick (Lexar): per API als ext4 (Formatieren, Einhängen, Freigabe mit ACL, 64 MB schreiben/lesen, Entfernen mit 409-Konflikt ohne `remove_shares`), per Web-UI als exFAT (Formatieren, Einhängen, Freigabe, Schreibrechte nur für den ACL-Benutzer, Entfernen mit „abschalten“: Unit, Drop-in, Freigabe und Mountpoint weg, Stick stromlos). Fehlender Stick: Mount-Versuch bricht dank Geräte-Drop-in nach 15 s ab (sysfs-delete und Rescan).

- `uninstall.sh` ohne Optionen: Dienst, Binary, Mount-Units samt Geräte-Drop-in, `/media/simplenas`, Exporte, sudoers-, sshd- und Docker-Drop-ins, CA (Trust-Store ohne Reste), lokale Gruppe `nas-docker` (Docker-Socket wieder `root:docker`), Samba auf Minimalkonfiguration und gestoppt, NFS-Server und WS-Discovery gestoppt, slapd gestoppt, SSSD deaktiviert mit geleertem Cache, `sss` aus `nsswitch.conf`, PAM ohne `pam_sss`/`mkhomedir`; `getent passwd <ldap-user>` leer, SSH-Passwortlogin wieder aus. Erhalten: `/etc/simplenas`, `/var/lib/simplenas`, LDAP-Datenbank, Homes, `/srv/data`. Mehrfach ausführbar.
- Neuinstallation nach dem einfachen Uninstall: Benutzer, Gruppen, Samba-Konten, Freigaben, Exporte, Drop-ins und der USB-Mount (Units werden beim Dienststart aus `mounts.json` neu erzeugt) kommen zurück; API-Login und SMB-Zugriff funktionieren.
- `uninstall.sh --purge --remove-packages --delete-homes`: Homes nach Vorab-Liste gelöscht, LDAP-Datenbank, Samba-Secrets, Konfiguration und Zustand entfernt, die von `install.sh` aufgezeichneten Pakete gepurgt (Docker nur entfernt, `/var/lib/docker` bleibt), keine `*.simplenas-orig`-Reste, keine lauschenden NAS-Ports mehr; `/srv/data` unangetastet. Anschließende Frischinstallation läuft durch.

- Übernahme lokaler Konten (`simplenas migrate-users`, im Installer als Schritt): Wegwerfkonto `migtest` (uid 1001, yescrypt-Hash, Gruppen sudo+docker) wird mit gleicher UID, Home und `{CRYPT}`-Hash ins LDAP übernommen und lokal entfernt; danach SSH-Passwortlogin und `sudo -S` mit dem alten Passwort über SSSD, falsches Passwort abgewiesen, Web-Login als Admin, SMB erst nach neuem Passwort (`NT_STATUS_LOGON_FAILURE` vorher, Home-Freigabe danach). Einfaches Uninstall stellt das Konto lokal mit dem alten Hash wieder her (pam_unix nimmt das alte, nicht das neue Passwort); die Neuinstallation übernimmt beide Konten erneut, auch das SSH-Admin-Konto des Pi, dessen Schlüssel-Login und NOPASSWD-sudo danach aus einer frischen Sitzung weiter funktionieren.
- macOS als SMB-Client: der Nutzer hat sich vom Mac aus im Finder mit seinem selbst angelegten NAS-Benutzer an einer Freigabe angemeldet und Dateien abgelegt (Finder-Metadaten auf dem exFAT-Stick). Nicht geprüft: Time Machine und die Anmeldung am Mac über die Verzeichnisdienste.
- Linux-Join-Skript gegen den Pi, Client: Ubuntu 24.04 in einem systemd-Container auf dem Pi (`docker run --privileged --cgroupns=host -v /sys/fs/cgroup:/sys/fs/cgroup:rw … /sbin/init`). Skript aus der UI geladen (Server-IP, Basis-DN und CA vorbelegt), `bash join-simplenas.sh --sudo` läuft in 30 s durch: SSSD mit Socket-Aktivierung ohne failed Units, `getent`/`id` für LDAP-Benutzer, Home per `override_homedir` unter `/home` und beim ersten Login angelegt (pam_mkhomedir), `su`/`sudo` mit LDAP-Passwort angenommen und mit falschem Passwort abgewiesen, `nas-sudo` darf sudo, andere nicht, Konto ohne *Lokale Anmeldung* wird trotz richtigem Passwort per Zugriffsfilter abgewiesen (auch mit `su -s /bin/bash`). Erneuter Lauf ist idempotent und repariert fehlgeschlagene Socket-Units. Hinweis für eigene Tests: `su - <user>` als root fragt nie nach einem Passwort, Passwortprüfungen daher aus einer Nicht-root-Sitzung oder per `sudo -S` machen.

Noch nicht auf Hardware getestet: md-RAID, ZFS-Pools, CIFS/NFS-Netzlaufwerke als Quelle, Time Machine, Windows-Clients, macOS-Anmeldung über die Verzeichnisdienste, das Join-Skript auf Fedora/RHEL, `--restore-services`.

## Plugins, Update und Rollback auf echter Hardware (2026-12-14)

Pi 5 „fry“ (Ubuntu 26.10), ausgehend von der Installation vom Vortag (Version `5f77f0f`, ein übernommener Benutzer, keine Freigaben):

Hinweis: Die Commit-Historie wurde am 14.12.2026 vor dem ersten Push nach GitHub umgeschrieben (Autor-Adresse auf die GitHub-noreply-Adresse). Kennungen wie `5f77f0f`, `64f09a6`, `7b12a38` oder `12a77ee` in diesen Notizen sind die damaligen Build-Versionen aus `git describe` und keine heute auflösbaren Commits; der Tag `v0.3.0` entspricht dem damaligen Stand `12a77ee`.

- **Update aus dem Release-Archiv** (`simplenas_<ver>_linux-arm64.tar.gz` entpackt, `install.sh --update -y --status-file …`): Versionsvergleich, `migrate --plan` mit dem neuen Binary (`0001-baseline` anstehend), Backup-Versuch mit dem alten Binary (hat noch kein `backup` → Warnung, kein Abbruch), Paket-Abgleich, Binary-Tausch mit `simplenas.prev`, alle Host-Schritte ohne Rückfragen (Konto-Übernahme übersprungen, Admin-Passwort nicht neu erzeugt), Migration, Neustart, API-Prüfung; Dauer 28 s, Statusdatei endet mit `done`. Danach `schema.json` mit dem Ledger, Scheduler mit Standard-Zeitplan `core.update-check` (04:00), Kern-Socket `/run/simplenas/core.sock` (0600).
- **Update aus dem Checkout** (`build/simplenas-linux-arm64`): wie oben, diesmal mit Backup durch das neue Binary (`simplenas-backup-<ver>-<ts>.tar.gz`, 5 KB, mit `ldap.ldif`), 21 s. Gleiche Version wird ohne `--force` abgelehnt.
- **Erstes getaggtes Release** (`v0.3.0`, annotierter Tag auf `12a77ee`; `make release` liefert `simplenas_v0.3.0_linux-arm64.tar.gz` mit Wurzelverzeichnis `simplenas-v0.3.0/` und `VERSION` = `v0.3.0`): Archiv und `SHA256SUMS` auf den Pi kopiert, Prüfsumme dort bestätigt, `install.sh --update -y --status-file …` vom Entwicklungsstand `12a77ee` auf `v0.3.0` in 34 s (Backup `simplenas-backup-12a77ee-…`, keine anstehenden Migrationen, Status `done`). Danach melden `simplenas version`, `GET /api/v1/public/info` und `GET /api/v1/public/update` `v0.3.0`, Plugin und Update-Zeitplan laufen weiter, `simplenas.prev` ist `12a77ee`.
- **Rollback** (`install.sh --rollback -y`, 2 s): voriges Binary zurück (ersetztes als `simplenas.failed`), Konfiguration und Zustand aus dem Backup des Updates, Dienst antwortet, Status `rolled_back`; das Plugin läuft nach dem Neustart weiter. Ohne `-y` und ohne Terminal brach das Skript früher stumm ab (EOF am Prompt) – es meldet das jetzt klar, und der Daemon übergibt `-y`.
- **Rollback und Update aus der Oberfläche/API**: `POST /api/v1/system/update/rollback` (202) und `POST /api/v1/system/update/upload` mit Archiv und SHA-256 (202; falsche Prüfsumme → 400 `checksum_mismatch`) starten `install.sh` als transiente Unit `simplenas-update.service`; die Phasen `staging → packages → host → migrating → restarting → done` sind über `GET /api/v1/public/update` auch ohne Sitzung zu verfolgen (der Neustart verwirft alle Sitzungen; deshalb pollt die Update-Karte diesen öffentlichen Endpunkt und verlangt danach eine neue Anmeldung). Die Update-Prüfung gegen das Platzhalter-Repository meldet sauber `repository … not found` statt zu scheitern.
- **Backups über die API**: anlegen (`has_ldap: true`), auflisten, herunterladen (Archiv enthält `meta.json`, `etc/simplenas/**`, `var/lib/simplenas/*.json`, `ldap.ldif`).
- **Beispiel-Plugin** (`make plugin-example`, 2,7 MB arm64-Paket mit `.sha256`): `simplenas plugin install … --sha256` und `enable` über die CLI (spricht mit dem Daemon über den Kern-Socket): Prozess läuft, Handshake, Einstellungen gepusht, Install-Hook einmal ausgeführt (ruft Kern-API `info`/`shares`), Health `ok`, Job-Art `plugin.example.hello` registriert, Navigationseintrag „Beispiel“ erscheint. Über die API: Manifest, Reverse-Proxy `/api/v1/plugins/example/api/status` mit Identität (`user`, `admin`, Gruppen), Einstellungen setzen (Geheimnis maskiert, Plugin erhält Klartext, `max_runs: 0` → 400 `invalid_settings` mit `field`), Zeitplan für den Plugin-Job anlegen und sofort ausführen (Lauf `ok`, Meldung „Moin Pi“, Log-Zeile), Freigabe mit Option `tagged: true` → `smb.conf` enthält `# plugin example` und `example:tagged = yes` unter den Kern-Zeilen, `testparm` ohne Beanstandung, Event `share.changed` beim Plugin angekommen; unbekannte Option → 400 `bad_plugin_option`. Plugin-Seite im iframe (`ui/index.html`, 200 mit Sitzung, 401 ohne, `X-Frame-Options: SAMEORIGIN`), Plugins-Seite, Freigabe-Editor mit Plugin-Abschnitt und Einstellungen → „Update & Backups“ in der UI (Vite-Dev-Proxy gegen den Pi) geprüft. `plugin uninstall --purge`: Hook ausgeführt, Paketverzeichnis, Daten, Geheimnisse, Zustand und der Plugin-Zeitplan entfernt; erneute Installation und Aktivierung in 3 s. Plugins überleben Daemon-Neustarts, Updates und Rollbacks (automatischer Neustart durch den Manager).
- Nicht auf Hardware geprüft: ein Upgrade mit breaking Migration (es gibt noch keine), der Plugin-Katalog (kein Katalog veröffentlicht), Paketinstallation und Units über die Kern-API (das Beispiel braucht keine), `install.sh --repair`, Downloads von GitHub Releases (Repository existiert noch nicht), die Rollback-Schaltfläche in der UI (nur der API-Aufruf dahinter).

Stolpersteine, die der Installer seitdem abfängt: Uhr ohne RTC weit in der Vergangenheit (apt lehnt Signaturen ab), dpkg-Sperre durch unattended-upgrades direkt nach dem ersten Online-Gehen, SSSD läuft als eigener Benutzer und braucht Leserechte auf die CA, Socket-aktivierte SSSD-Responder, `docker.socket` ignoriert die Gruppe aus `daemon.json`, Cloud-Images verbieten SSH-Passwortlogin, `sss_cache` steckt in `sssd-tools`, WS-Discovery heißt `wsdd-server`, nach `mkfs.exfat` fehlt ohne `udevadm trigger` das Dateisystem in lsblk und `/dev/disk/by-uuid`.

Stolpersteine beim Deinstallieren, die seitdem abgefangen sind: ein wiederholter Installer-Lauf hatte die eigene `sssd.conf` und `daemon.json` als „Original“ gesichert, worauf das Uninstall sie wiederherstellte und SSSD weiterlief (Sicherungen mit SimpleNAS-Marker werden jetzt verworfen, der Installer legt keine an); `update-ca-certificates` ohne `--fresh` ließ die Symlinks der entfernten CA stehen; der Purge von `docker.io` löscht auf Ubuntu `/var/lib/docker`; Samba (`ldapsam:trusted`) verlangt die primäre Gruppe eines Benutzers als LDAP-Gruppe, sonst scheitert der SMB-Login mit `NT_STATUS_INTERNAL_DB_CORRUPTION` (übernommene Konten bekommen deshalb `nas-users`); `/etc/sudoers.d/simplenas` sortierte hinter einer Datei `sandroschmidt` und überschrieb deren NOPASSWD-Regel (heißt jetzt `00-simplenas`); ein LDAP-Benutzer mit dem Namen eines lokalen Kontos vererbte diesem über NSS seine Gruppen und hebelte eine NOPASSWD-sudoers-Regel aus (solche Namen lehnt die UI jetzt mit eigener Meldung ab; auf einem Pi, dessen Ubuntu-Konto so heißt wie der eigene Mac-Benutzer, braucht der NAS-Benutzer deshalb einen anderen Namen).

## Compose-Updates auf echter Hardware (2026-12-14)

Pi 5 „fry“ (Ubuntu 26.10, Docker Compose 2.40.3 aus dem Ubuntu-Paket), Checkout `43c537a` (Feature-Commit `79def44` plus README- und Testnotizen-Commits) per rsync nach `~/simplenas` und `install.sh --update --force -y --status-file …`: `v0.3.0` → `v0.3.0-5-g43c537a` in 29 s, Backup `simplenas-backup-v0.3.0-20261214-111510.tar.gz`, keine anstehenden Migrationen, Statusdatei endet mit `done`. Geprüft über die API (curl) mit einem temporären Admin-Konto `composetest`, das danach wieder gelöscht wurde.

- **Testprojekt** `/srv/compose/test/compose.yaml` (Dienst `web`, Image `nginx:alpine`, Port 8089:80). Das lokale Tag wurde vorher absichtlich veraltet (`docker pull nginx:1.25-alpine && docker tag nginx:1.25-alpine nginx:alpine`), dann `docker compose up -d`; nginx antwortet mit HTTP 200 auf :8089. `GET /api/v1/docker/containers` listet das Projekt `test` mit `running: 1`, `updatable: true`, `config_files: ["/srv/compose/test/compose.yaml"]`, `working_dir: "/srv/compose/test"`, `env_files: null` (`GET /api/v1/docker/info` enthält wie vorgesehen keine Projekte).
- **Manuelles Update** `POST /api/v1/docker/projects/test/update` mit `{"prune": false}`: 200 `{ok: true, log}` nach 16 s. Das Log ist ein String und beginnt mit `$ docker compose -p test -f /srv/compose/test/compose.yaml --project-directory /srv/compose/test pull --ignore-buildable`, dann die Layer-Zeilen des echten Downloads (` web Pulling`, `… Pulling fs layer`), dann der Schritt `up -d --remove-orphans`. Container `test-web-1` wurde neu erzeugt (`e7653093` → `2cfa9472`), Image `516475cc` → `25a0ee12` (aktuelles `nginx:alpine`), nginx weiter mit 200 erreichbar. Daemon-Log: `compose update started project=test prune=false user=composetest` und 16 s später `compose update finished project=test`.
- **Fehlerpfade** wie dokumentiert: unbekanntes Projekt → 404 `not_found` (`compose project not found: "nosuch"`); Zeitplan `core.compose-update` ohne `project` → 400 `invalid_params` (`missing required parameter "project"`); Cron `99 3 * * *` → 400 `invalid_cron` (`end of range (99) above maximum (59)`).
- **Geplanter Lauf**: Tag erneut veraltet und `docker compose up -d` (Container wieder auf dem alten Image). `POST /api/v1/schedules` mit `{"name": "Compose-Test", "kind": "core.compose-update", "params": {"project": "test", "prune": false}, "cron": "20 11 * * *"}` → 201, `next_run` 2026-12-14T11:20:00+01:00, `enabled: true`. Um 11:20:00,002 startete der Scheduler den Lauf (`trigger=cron`), nach 3,7 s `ok=true` mit der Meldung „test: 1 container(s) recreated“. `GET /api/v1/schedules/{id}/runs` liefert den Lauf mit `trigger: "cron"`, `ok: true`, Start-/Endzeit und den Log-Zeilen (`pull` kurz, weil die Layer schon lokal waren: ` web Pulling`, ` web Pulled`; dann ` Container test-web-1  Recreate` … `Recreated` … `Starting` … `Started`). Danach zeigt der Zeitplan `next_run` am Folgetag, `running: false` und `last_run.ok: true` mit derselben Meldung; der Container (`c323be55`) läuft auf dem aktuellen Image, HTTP 200.
- **Aufräumen und Endzustand**: `DELETE /api/v1/schedules/{id}` → 204, es bleibt nur „Update-Prüfung“; `docker compose down` (Netz `test_default` entfernt), `/srv/compose` gelöscht, `nginx:alpine` und `nginx:1.25-alpine` entfernt, 0 Container. Das temporäre Admin-Konto per `DELETE /api/v1/users/composetest?delete_home=true` → 200 gelöscht, es bleibt der eine LDAP-Benutzer. Der Pi bleibt auf `v0.3.0-5-g43c537a` (`simplenas.prev` = `v0.3.0`), Beispiel-Plugin aktiviert und laufend, `simplenas` und `smbd` aktiv.
- Nicht auf Hardware geprüft: `prune: true` (Image-Prune), Projekte mit `env_files` oder mehreren Compose-Dateien, die 409-Kollision `running` bei gleichzeitigem Update desselben Projekts sowie die Oberfläche (Schaltflächen „Aktualisieren“/„Zeitplan“ auf der Docker-Seite, Seite „Zeitpläne“) – die UI wurde nur im Browser gegen die Mock-API geprüft, auf dem Pi lief alles über curl.

## Cloud-Sync-Plugin auf echter Hardware (2026-12-14)

Pi 5 „fry“ (Ubuntu 26.10, Kern `v0.3.0-5-g43c537a`), Paket `make plugin-cloud-sync` (2,9 MB arm64, `.sha256`), Tests über die API (curl) mit einem temporären Admin-Konto `cloudtest`; als Gegenstellen dienten ein Remote vom Typ `local` (über „Eigener rclone-Typ“) und ein WebDAV-Server auf dem Pi selbst (`rclone serve webdav` als transiente Unit `cloudsync-webdav` auf 127.0.0.1:8090 mit Benutzer/Passwort).

- **Installation und Install-Hook**: `simplenas plugin install … --sha256` und `plugin enable`. Die CLI meldete nach 15 s „still starting (installing)“, weil der Install-Hook `rclone` über die Kern-API (`POST /plugin/v1/packages`, erster Einsatz auf Hardware) per apt installierte; nach ~35 s lief das Plugin, `rclone v1.69.3` liegt unter `/usr/bin`, der Eintrag steht in `/etc/simplenas/installed-packages`. `rclone.conf` (0600) in `/etc/simplenas/plugins/cloud-sync/`, Datenverzeichnisse `runs/`, `bisync/`, `tmp/` unter `data/`. Navigationseintrag „Cloud-Sync“, Job-Art `plugin.cloud-sync.task` beim Scheduler registriert.
- **Remotes**: Anlegen (`local` als eigener Typ, WebDAV mit Passwort), Liste mit maskierten Geheimnissen, Aktualisieren mit Platzhalter behält das Passwort, Fehlerpfade (ungültiger Name, Duplikat, Typwechsel → 400 mit `field`), Verbindungstest (`lsjson` + `about`: Einträge, Beispielnamen, belegter Platz). Das in Go nachgebaute `rclone obscure` ist kompatibel: `rclone reveal` auf den gespeicherten Wert liefert das Klartext-Passwort.
- **Aufträge und Zeitpläne**: Anlegen mit Cron erzeugt den Kern-Zeitplan „Cloud-Sync: <Name>“ (Parameter `task`, Zeitlimit 720 min oder der eingestellte Wert); Validierung (doppelter Name, `/etc` als lokaler Pfad, `99 * * * *`) → 400 mit `field`, ohne Zeitplan-Anlage. Probelauf und echter Lauf, Lauf-Detail mit Befehlszeile, INFO-Zeilen je Datei und STATS-Zeile; Ausschlüsse greifen (`.recycle/**`, `Thumbs.db` → 2 statt 4 Dateien). Cron-Änderung ersetzt den Zeitplan (neue ID, alte gelöscht), Zeitplan über den Kern sofort gestartet (`POST /api/v1/schedules/{id}/run`) landet in beiden Historien (Kern: `manual`, Plugin: `schedule`); der echte Cron-Lauf `*/5` kam um 13:30:00,002 und war nach 0,13 s fertig („0 Dateien übertragen, 4 geprüft“). Remote in Benutzung → 409 `in_use`.
- **Sicherheitsstopp**: Spiegeln Cloud → NAS von einem leeren Remote-Pfad in einen nicht leeren Ordner bricht vor rclone ab (Meldung nennt „Kopieren“ oder „Erzwingen“ als Auswege); Health meldet danach `degraded` („1 Auftrag mit fehlgeschlagenem letzten Lauf“).
- **Gefundener und behobener Fehler**: Die erste Fassung entfernte den führenden Schrägstrich des Remote-Pfads; beim Typ `local` schrieb rclone deshalb relativ zum Arbeitsverzeichnis des Plugins (`/usr/lib/simplenas/plugins/cloud-sync/srv/…`). Jetzt bleibt der Schrägstrich erhalten (andere Backends ignorieren ihn), bei lokalen Remotes muss der Pfad absolut sein, und der Prozess wechselt beim Start in sein Datenverzeichnis. Das **Plugin-Update** mit dem korrigierten Paket gleicher Version lief über `plugin install` (stoppen, Verzeichnis tauschen, `cloud-sync.prev` bleibt, Start, Install-Hook): Remotes, Aufträge und Zeitpläne blieben erhalten, der Push landete danach in `/srv/cloudsync-test/remote`.
- **Bisync**: erster Lauf automatisch mit `--resync` („… (Resync)“), danach ohne; Änderungen beider Seiten werden zusammengeführt, eine Löschung auf der Remote-Seite kam lokal an. Stolperstein beim Testen: `rclone serve webdav` hält Verzeichnislisten 5 min im Cache, direkt auf der Platte geänderte Dateien sieht es erst nach Neustart.
- **Abbrechen**: langer Lauf (`--bwlimit 1M` auf 20 MiB), währenddessen Bearbeiten und Löschen → 409 `running`, `cancel` → Lauf endet mit „abgebrochen“ (rclone per SIGTERM, Exit 143).
- Noch nicht auf Hardware geprüft: die Plugin-Seite im Browser (nur die API), echte Cloud-Anbieter mit OAuth-Token, S3 und `crypt`, der Stopp bei nicht eingehängtem Datenträger, das Zeitlimit eines Zeitplans.
