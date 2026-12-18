# SimpleNAS – Architektur

Dieses Dokument beschreibt den Aufbau von SimpleNAS ab der Plugin-fähigen
Generation: den Kern-Daemon, die Weboberfläche, die Host-Skripte, das
Plugin-System mit externen Prozessen, den Scheduler sowie Update, Upgrade,
Backup und Rollback. Es ist zugleich die Spezifikation, gegen die Kern,
Oberfläche und Plugins entwickelt und getestet werden. Wie man ein Plugin
schreibt, steht in [plugins.md](plugins.md).

## 1. Ziele und Leitlinien

* **Ein Kern, ein Binary.** `simplenas` ist Daemon und Verwaltungs-CLI in
  einem statisch gelinkten Go-Programm mit eingebetteter Vue-Oberfläche.
  Es läuft als root, weil es Mounts, Samba, LDAP und systemd verwaltet.
* **Plugins sind eigene Programme.** Sie werden unabhängig vom Kern
  installiert, aktualisiert und entfernt. Der Kern startet und überwacht
  sie und spricht mit ihnen über ein versioniertes HTTP/JSON-Protokoll auf
  Unix-Sockets. Plugins können in jeder Sprache geschrieben sein; für Go
  gibt es ein SDK.
* **Der Host-Zustand ist reproduzierbar.** Alles, was SimpleNAS am System
  verändert, ist entweder aus `/etc/simplenas` und `/var/lib/simplenas`
  ableitbar oder dort protokolliert (installierte Pakete, übernommene
  Konten, Plugin-Units). `install.sh` ist idempotent und ist zugleich der
  Update-Pfad; `uninstall.sh` stellt den Zustand vor der Installation
  wieder her.
* **Update ohne Datenverlust, Upgrade mit Schranken.** Ein Update ersetzt
  das Binary und wendet rückwärtskompatible Migrationen an. Ein Upgrade
  enthält mindestens eine als *breaking* markierte Migration; es verlangt
  ein Backup und eine ausdrückliche Bestätigung und bietet einen Rollback.
* **Testbar ohne Pi.** Jede Komponente, die Systemkommandos ausführt, tut
  das über eine austauschbare Schnittstelle (Runner, Launcher, Clock), so
  dass Lebenszyklen, Migrationen, Updates und Protokolle in `go test`
  laufen. Die Hardware-Tests stehen in [testing.md](testing.md).

## 2. Komponenten

```
┌──────────────────────────── Browser ─────────────────────────────┐
│ Vue-SPA (eingebettet)  ·  Plugin-Seiten (generisches Formular     │
│ aus Manifest oder iframe auf /plugins/<id>/ui/)                   │
└───────────────┬──────────────────────────────────────────────────┘
                │ HTTPS  /api/v1/…   /plugins/<id>/ui/…
┌───────────────▼────────────── simplenas (root) ──────────────────┐
│ server: Auth, REST-API, statische Dateien, Reverse-Proxy          │
│ users/ldap · shares(samba,nfs) · storage · docker · files · tls   │
│ scheduler · migrate · backup · update · plugins (Manager)         │
│   ▲ Kern-API für Plugins            │ Plugin-Protokoll v1         │
│   │ unix:/run/simplenas/core.sock   ▼ unix:/run/simplenas/plugins/<id>.sock
└───┼─────────────────────────────────┼────────────────────────────┘
    │                                 │  Kindprozesse, überwacht
┌───┴─────────────┐   ┌───────────────┴────────────┐
│ Plugin "clamav" │   │ Plugin "cloud-sync" (rclone)│  …  /opt/simplenas/plugins/<id>/
└─────────────────┘   └────────────────────────────┘
        │ apt, systemd, smb.conf-Fragmente, Zeitpläne, Events  (über die Kern-API)
┌───────▼──────────────────── Host (Ubuntu / Raspberry Pi OS) ─────┐
│ slapd · sssd · smbd/nmbd · nfs-server · docker · systemd-Units   │
└──────────────────────────────────────────────────────────────────┘
```

Go-Pakete im Kern (alle unter `internal/`, nur `pkg/pluginsdk` ist für
Fremdcode gedacht):

| Paket        | Aufgabe |
|--------------|---------|
| `config`     | `/etc/simplenas/config.yaml` laden, validieren, speichern (neu: Abschnitt `update`). |
| `state`      | JSON-Dokumente unter `/var/lib/simplenas` mit Dokument-Locks. |
| `httpx`      | JSON-Antworten, Fehlerformat, Body-Decoder für alle Handler. |
| `server`     | Routing, Sessions, CSRF, statische Dateien, Zusammenbau aller Dienste. |
| `version`    | Semver-Parsing und -Vergleich (auch `git describe`-Formen). |
| `migrate`    | Versionierte Migrationen des Kern-Zustands mit Ledger `schema.json`. |
| `backup`     | Sicherung/Wiederherstellung von Konfiguration, Zustand und LDAP-Dump. |
| `update`     | Update-Quellen (GitHub Releases, lokale Datei), Verifikation, Start von `install.sh --update`, Statusdatei. |
| `scheduler`  | Cron-Zeitpläne, Job-Arten, Läufe und Historie. |
| `plugins`    | Manifest, Paketformat, Zustand, Prozess-Launcher, Protokoll-Client, Reverse-Proxy, Kern-API für Plugins, Freigabe-Hooks. |
| `pkg/pluginsdk` | Go-SDK: implementiert das Plugin-Protokoll serverseitig und die Kern-API clientseitig. |

Die vorhandenen Fachpakete (`ldap`, `users`, `shares`, `samba`, `nfs`,
`storage`, `raid`, `docker`, `files`, `tls`, `system`, `sysutil`) bleiben
unverändert in ihrer Rolle; `shares`/`samba` erhalten Hooks für
Plugin-Optionen (Abschnitt 7.9).

## 3. Dateilayout auf dem Host

```
/opt/simplenas/                          alle Programmdateien (gehört root, nicht als Freigabe erlaubt)
  bin/simplenas                          Binary (Update legt simplenas.prev daneben)
  plugins/<id>/                          installiertes Plugin-Paket (plugin.json, bin/, ui/)
  install.sh, uninstall.sh, simplenas.service   Kopien für Rollback und Deinstallation
/usr/local/bin/simplenas                 Link auf /opt/simplenas/bin/simplenas
/etc/simplenas/
  config.yaml                            Daemon-Konfiguration (0600)
  install-options                        gemerkte Entscheidungen des Installers (Abschnitt 5.2)
  ldap.secret, tls/, credentials/        Geheimnisse (0600)
  installed-packages                     Pakete, die SimpleNAS oder Plugins installiert haben
  plugins/<id>/                          Geheimnisse eines Plugins (vom Plugin verwaltet, 0700)
/var/lib/simplenas/
  shares.json, mounts.json, …            Kern-Zustand (ein Dokument je Fachbereich)
  schema.json                            Migrations-Ledger (Abschnitt 5.5)
  schedules.json, runs/<schedule-id>.json  Zeitpläne und Lauf-Historie
  plugins.json                           installierte Plugins, aktiviert ja/nein, Version, Hook-Status
  plugins/<id>/settings.json             Einstellungen eines Plugins (vom Kern verwaltet, 0600)
  plugins/<id>/data/                     Arbeitsverzeichnis des Plugins (vom Plugin verwaltet)
  local-users/                           übernommene lokale Konten (siehe README)
  backups/simplenas-backup-<ver>-<ts>.tar.gz   Sicherungen (Aufbewahrung: 5)
  update/                                heruntergeladene Release-Archive, status.json
/run/simplenas/core.sock                 Kern-API für Plugins (0600)
/run/simplenas/plugins/<id>.sock         Protokoll-Socket eines Plugins (0600, Verzeichnis 0700)
/var/log/simplenas-install.log           Protokoll von install.sh, auch für Updates
```

## 4. Versionierung und Release-Artefakte

* Versionen folgen **Semver** mit Git-Tags `vMAJOR.MINOR.PATCH` (optional
  `-rc.1`). `make release` schreibt `git describe --tags --always --dirty`
  per `-ldflags -X main.Version=…` ins Binary. Ein Binary ohne Tag
  (`5f77f0f`, `dev`) gilt als Entwicklungsstand: jedes Release ist neuer.
* `internal/version` parst `v1.2.3`, `1.2.3`, `v1.2.3-rc.1`,
  `v1.2.3-4-gabcdef0`, `v1.2.3-4-gabcdef0-dirty`, `dev`, `abcdef0` und
  vergleicht nach Semver (Pre-Releases sind kleiner als das Release,
  Commit-Abstand zählt als Pre-Release). `Major()` entscheidet, ob ein
  Release ein *Upgrade* ist (anderer Major oder vom Release als breaking
  gekennzeichnet).
* **Kern-Release** = GitHub Release mit den Assets
  `simplenas_<version>_linux-arm64.tar.gz`, `simplenas_<version>_linux-amd64.tar.gz`
  (optional) und `SHA256SUMS`. Das Archiv enthält ein Verzeichnis
  `simplenas-<version>/` mit `simplenas` (Binary), `install.sh`,
  `uninstall.sh`, `scripts/simplenas.service`, `VERSION`, `README.md`,
  `README.en.md`, `docs/`. Enthält der Release-Text die Zeile `Breaking: yes`, zeigt die
  Oberfläche ein Upgrade an.
* **Plugin-Release** = Archiv `simplenas-plugin-<id>_<version>_linux-<arch>.tar.gz`
  plus `.sha256`-Datei (Abschnitt 7.3). Ein optionaler Katalog
  (`plugins.json`, Abschnitt 7.4) listet verfügbare Plugins.
* `config.yaml`, Abschnitt `update`:

  ```yaml
  update:
    source: github            # github | none
    github_repo: sandschm/SimpleNAS
    channel: stable           # stable | prerelease
    check: true               # täglicher Check über den Scheduler (Job core.update-check)
    auto_install: false       # Updates (keine Upgrades) automatisch einspielen
    plugin_catalog: https://…/plugins.json   # optional
  ```

## 5. Update, Upgrade, Backup, Rollback

### 5.1 Begriffe

| Begriff  | Bedeutung | Voraussetzungen |
|----------|-----------|-----------------|
| Update   | Neues Binary gleicher Major-Version; alle anstehenden Migrationen sind rückwärtskompatibel. | Backup wird automatisch angelegt. |
| Upgrade  | Mindestens eine anstehende Migration ist `breaking` oder der Major wechselt. | Backup Pflicht, ausdrückliche Bestätigung (`--upgrade` bzw. Upgrade-Button), Rollback-Hinweis. |
| Rollback | Rückkehr zum vorherigen Binary und zur Sicherung, die das Update angelegt hat. | `simplenas.prev` und das Backup des Updates existieren. |
| Repair   | `install.sh --repair`: Host-Konfiguration ohne Binary-Wechsel neu anwenden (nach OS-Änderungen). | – |

### 5.2 Ein einziger Update-Pfad: `install.sh --update`

Alle Wege (CLI, `make deploy`, Oberfläche) laufen über dasselbe Skript.
`install.sh` erkennt eine bestehende Installation an `/etc/simplenas/config.yaml`
und `/opt/simplenas/bin/simplenas` (bis v0.3.3: `/usr/local/bin/simplenas`). Modi:

| Aufruf | Verhalten |
|--------|-----------|
| `install.sh` (frisch) | Wie bisher: fragt Domain, NetBIOS, Passwort; installiert alles. |
| `install.sh` (bestehend) | Verhält sich wie `--update` und sagt das. |
| `install.sh --update [-y]` | Keine Rückfragen zu Domain/Passwörtern (kommen aus config.yaml). Ablauf unten. Bricht ab, wenn breaking Migrationen anstehen (Exit 3, Status `upgrade_required`). |
| `install.sh --upgrade [-y]` | Wie `--update`, erlaubt breaking Migrationen. Ohne `-y` wird `UPGRADE` abgefragt. |
| `install.sh --rollback` | Stellt `simplenas.prev` und die Sicherung des letzten Updates wieder her. |
| `install.sh --repair` | Alle Host-Schritte erneut, Binary bleibt. |
| `--no-docker`/`--with-docker`, `--no-zfs`/`--with-zfs`, `--no-disable-services`/`--disable-services`, `--keep-wifi`, `--keep-bluetooth` | Entscheidungen, die sich der Host merkt (unten). |
| `--status-file PATH` | Schreibt nach jedem Schritt eine Statuszeile (5.3). Die Oberfläche benutzt `/var/lib/simplenas/update/status.json`. |
| `--version` | Gibt die Version des mitgelieferten Binaries aus. |

Ablauf von `--update`/`--upgrade`:

1. Neues Binary finden: `build/simplenas-linux-<arch>` (Repo-Checkout) oder
   `simplenas` neben dem Skript (Release-Archiv). Version per
   `<neu> version` lesen und mit `simplenas version` vergleichen; gleich
   oder älter → nur mit `--force`.
2. `<neu> migrate --plan --config /etc/simplenas/config.yaml`: listet
   anstehende Migrationen; Exit 3 bedeutet *breaking*. Ohne `--upgrade`
   endet das Skript hier mit Status `upgrade_required`.
3. Backup: `simplenas backup create --reason update` (altes Binary) →
   Pfad in `/var/lib/simplenas/update/last-backup`.
4. Pakete: der normale Paket-Schritt (idempotent, neue Pakete werden in
   `installed-packages` vermerkt).
5. Binary: `install -m 0755 <neu> /opt/simplenas/bin/simplenas.new`;
   `mv simplenas simplenas.prev`; `mv simplenas.new simplenas`.
   Liegt das Binary noch als Datei unter `/usr/local/bin/simplenas` (bis
   v0.3.3), zieht `adopt_old_layout` vorher Binary, `.prev` und Plugin-Pakete
   nach `/opt/simplenas` um. `/usr/local/bin/simplenas` und
   `/usr/lib/simplenas/plugins` bleiben dabei als Links bestehen, damit auch
   eine ältere Version nach einem Rollback ihre Plugins findet. `--repair`
   und `--rollback` ziehen ebenso um. Plugin-Pakete unter dem alten Pfad
   ziehen auch dann um, wenn das Binary schon am neuen Ort liegt (dieses
   Skript mit einem Binary bis v0.3.3). Test: `scripts/test-layout.sh`.
6. Host-Konfiguration: dieselben idempotenten Schritte wie bei der
   Installation (slapd-Schema, sssd.conf, sudoers, Samba/NFS/Avahi,
   Docker-Gruppe, Unit-Datei, Firewall). Keine Übernahme lokaler Konten
   im Update-Modus (`--keep-local-users` ist implizit; `simplenas
   migrate-users` bleibt manuell möglich).
7. `simplenas migrate [--upgrade]` wendet die anstehenden Migrationen an.
8. `systemctl restart simplenas`; danach bis zu 30 s auf
   `GET /api/v1/public/info` warten. Antwortet der Dienst nicht, führt
   das Skript automatisch `--rollback` aus und meldet `failed`.
9. Status `done` mit alter und neuer Version.

**Gemerkte Entscheidungen.** Eine Neuinstallation schreibt
`/etc/simplenas/install-options` mit `docker`, `zfs`, `services-off`,
`wifi-off` und `bluetooth-off` als `yes` oder `no`; spätere Läufe ändern nur,
was auf ihrer Befehlszeile steht. `decide` fragt der Reihe nach:
Befehlszeile, Datei, Zustand des Hosts, Standard. Der Zustand zählt nur bei
Installationen bis v0.3.3, die nichts gespeichert haben: fehlt `docker.io`
oder `zfsutils-linux`, bleibt es weg; gibt es `disabled-services` nicht,
bleiben die Dienste an; WLAN und Bluetooth richten sich nach den Overlays in
`config.txt`. Geraten wird bei jedem Lauf neu, gespeichert wird es nicht.
Läuft die Installation selbst über WLAN, bleibt es an und zählt nicht als
Entscheidung. Außerhalb von Ubuntu wird ZFS nur auf ausdrücklichen Wunsch
neu gebaut. Was ein Lauf auslässt, nennt die Zeile „Left alone“. Abschalten
können nur Neuinstallation und `--repair`.

**Abbrüche.** Nach `arm_traps` gilt nur ein Ende über `leave` als gewollt.
Jedes andere (ein Befehl scheitert unter `set -e`, eine Variable fehlt,
`SIGHUP`/`SIGINT`/`SIGTERM`, das Terminal ist weg) läuft über einen EXIT-Trap
in `die`: ab dem Binary-Tausch genau ein Rollback, in jedem Fall der Status
`failed` mit Schritt, Zeile und Befehl. Der Rollback selbst lässt sich nicht
unterbrechen. Neue Ausstiege im Skript müssen deshalb `leave` oder `die`
benutzen, nie `exit`. Hat eine Neuinstallation schon ein Notfall-Passwort
erzeugt, zeigt `die` es an, weil spätere Läufe es nicht mehr ausgeben.
Nicht abgedeckt sind `SIGKILL` und Stromausfall. Test:
`scripts/test-install.sh`.

Plugins werden vom Daemon beim Start wieder gestartet; ein Update des
Kerns ändert nichts an installierten Plugins. Wird der Protokoll-Stand des
Kerns erhöht, lehnt er inkompatible Plugins beim Handshake mit einer klaren
Fehlermeldung ab (Status `incompatible`).

### 5.3 Statusdatei

`install.sh --status-file` schreibt nach jedem Schritt die ganze Datei neu:

```json
{"phase":"migrating","ok":null,"message":"Applying 2 migrations","from":"v0.2.0","to":"v0.3.0",
 "mode":"update","started":"2026-12-14T01:02:03Z","updated":"2026-12-14T01:02:40Z","log":"/var/log/simplenas-install.log"}
```

`phase` ∈ `downloading | verifying | staging | planning | backup | packages |
binary | host | migrating | restarting | done | failed | upgrade_required |
rolled_back`. `ok` ist `true`/`false` nur in Endzuständen. Auch ein
abgebrochener Lauf endet in `failed` (5.2, Abbrüche). Der Daemon
liest die Datei für `GET /api/v1/system/update`; ein Lauf gilt als aktiv,
solange die transiente Unit `simplenas-update.service` existiert.
`GET /api/v1/public/update` liefert `current` und `status` ohne Sitzung:
der Neustart des Dienstes verwirft alle Sitzungen, und die Oberfläche
muss das Ende des Laufs trotzdem anzeigen können (danach neu anmelden).

### 5.4 Start aus der Oberfläche

`POST /api/v1/system/update/install` lädt das Release-Archiv nach
`/var/lib/simplenas/update/<version>/`, prüft `SHA256SUMS`, entpackt es
(Pfadprüfung gegen `..` und absolute Pfade, Größenlimit 200 MB) und startet

```
systemd-run --unit simplenas-update --collect --quiet \
  -p StandardOutput=append:/var/log/simplenas-install.log \
  /bin/bash <dir>/simplenas-<version>/install.sh --update -y \
  --status-file /var/lib/simplenas/update/status.json
```

Die transiente Unit überlebt den Neustart von `simplenas.service`. Die
Oberfläche fragt den Status alle 2 s ab, zeigt die Phase an und lädt nach
`done` neu. Upload eines Archivs (`POST …/update/upload`) nimmt denselben
Weg ohne Download.

### 5.5 Migrationen (`internal/migrate`)

* Eine Migration ist `{ID, Title, Breaking bool, Up func(ctx, Env) error}`.
  IDs sind `NNNN-kurzname` und werden aufsteigend angewendet. `Env`
  gibt Zugriff auf `config.Config`, `state.Store`, den LDAP-Client
  (optional, nil in Tests), Logger und ein Dry-Run-Flag.
* Ledger `/var/lib/simplenas/schema.json`:
  `{"applied":[{"id":"0001-baseline","version":"v0.3.0","at":"…"}],"core_version":"v0.3.0"}`.
* `simplenas migrate --plan` druckt anstehende Migrationen (Exit 0 keine,
  Exit 2 nur kompatible, Exit 3 mindestens eine breaking).
  `simplenas migrate [--upgrade]` wendet an und bricht beim ersten Fehler
  ab (bereits erfolgreiche Migrationen bleiben eingetragen).
* Beim Daemon-Start werden anstehende **nicht**-breaking Migrationen
  automatisch angewendet. Steht eine breaking Migration an, startet der
  Daemon trotzdem, setzt aber `maintenance: "upgrade_required"` in
  `GET /api/v1/public/info`; die Oberfläche zeigt ein Banner.
* Plugins versionieren ihre eigenen Daten selbst (Abschnitt 7.6).
* Die erste Migration `0001-baseline` legt nur den Ledger an. Neue
  Fachmigrationen kommen dazu, sobald sich ein Dokumentformat ändert.

### 5.6 Backups (`internal/backup`)

* `simplenas backup create [--reason TEXT] [--out DIR]` schreibt
  `simplenas-backup-<version>-<YYYYMMDD-HHMMSS>.tar.gz` (0600) mit
  `meta.json` (`version`, `created`, `hostname`, `reason`),
  `etc/simplenas/**` (ohne `plugins/<id>/` großer Daten, aber mit
  Geheimnissen – die Datei ist nur für root lesbar), `var/lib/simplenas/*.json`,
  `var/lib/simplenas/plugins/<id>/settings.json`, `var/lib/simplenas/local-users/**`,
  `var/lib/simplenas/runs/**` und `ldap.ldif` (`slapcat -n 1`, falls
  vorhanden). Plugin-Arbeitsverzeichnisse (`plugins/<id>/data`) sind
  ausgenommen.
* `simplenas backup list`, `simplenas backup restore FILE [--with-ldap]`
  (stellt Dateien her; LDAP nur auf Wunsch per `slapadd` bei gestopptem
  slapd), `simplenas backup prune --keep 5`.
* API: `GET /api/v1/system/backups`, `POST /api/v1/system/backups`,
  `GET /api/v1/system/backups/{name}` (Download), `DELETE …/{name}`.
* Der Scheduler kennt die Job-Art `core.backup` (ohne Standard-Zeitplan).

### 5.7 Rollback

`install.sh --rollback` (auch `POST /api/v1/system/update/rollback`, das
die transiente Unit mit `--rollback` startet): `systemctl stop simplenas`,
`simplenas.prev` → `simplenas`, Dateien aus dem in `update/last-backup`
genannten Archiv zurückspielen (ohne LDAP, außer `--with-ldap`), Unit-Datei
neu schreiben, `systemctl start simplenas`, Status `rolled_back`.

## 6. Scheduler (`internal/scheduler`)

* Läuft im Daemon. Zeitpläne sind persistent (`schedules.json`), Läufe
  je Zeitplan als Ring der letzten 20 (`runs/<id>.json`).
* **Job-Art** (`Kind`): `{kind, label{de,en}, description{de,en}, params []ParamSpec, source}`.
  `source` ist `core` oder `plugin:<id>`. Kern-Arten: `core.update-check`,
  `core.backup`, `core.prune-backups`, `core.compose-update`. Plugins liefern ihre Arten im
  Manifest; der Plugin-Manager registriert sie als `plugin.<id>.<kind>`
  beim Aktivieren und entfernt sie beim Deaktivieren (bestehende
  Zeitpläne bleiben erhalten und werden als `orphaned` angezeigt).
* **ParamSpec**: `{key, type, label{de,en}, required, default, options[]}`
  mit `type ∈ string | int | bool | select | path | share | mount | text`.
  `share`/`mount` rendert die Oberfläche als Auswahl bestehender Objekte;
  der Scheduler validiert nur Typ und Pflicht.
* **Zeitplan**: `{id, name, kind, params, cron, enabled, timeout_minutes (Default 120),
  created, updated, last_run {started, finished, ok, message}, next_run}`.
  `cron` ist ein Standard-Fünf-Felder-Ausdruck oder `@hourly|@daily|@weekly|@monthly`
  (Parser: `robfig/cron/v3`, lokale Zeitzone des Hosts). Verpasste Läufe
  während eines Neustarts werden nicht nachgeholt; ein einziger verpasster
  Termin läuft beim nächsten Durchgang einmal. Die Schleife wartet auf den
  nächsten Termin, prüft aber spätestens alle 30 Sekunden gegen die
  Wanduhr: Timer messen verstrichene Zeit, und nach dem Booten eines Pi
  ohne gepufferte Uhr springt die Wanduhr, sobald NTP antwortet.
* **Boot-Uhr** (`internal/bootclock`): Der Dienst setzt beim Start, alle
  15 Minuten und beim Beenden die Änderungszeit von
  `/var/lib/systemd/timesync/clock`. systemd stellt die Uhr beim Booten auf
  den neuesten Wert aus Build-Zeit, `/usr/lib/clock-epoch` und dieser Datei;
  der Pi startet so mit der Zeit, zu der er zuletzt lief, statt Monate
  zurück. Ist `systemd-timesyncd` installiert, pflegt der die Datei selbst
  und SimpleNAS lässt sie in Ruhe; der Zeitstempel wird nie zurückgesetzt.
* **Runner**: ein Lauf je Zeitplan gleichzeitig (ein zweiter Trigger wird
  als `skipped` protokolliert); Handler bekommen `ctx` mit Timeout und
  eine `log(line)`-Funktion; Ergebnis `{ok, message, log}`.
  `RunNow(id)` startet sofort. Die Uhr ist injizierbar (`Clock`), damit
  Tests Zeit vorspulen können.
* API (admin): `GET /api/v1/jobs` (Arten), `GET/POST /api/v1/schedules`,
  `GET/PUT/DELETE /api/v1/schedules/{id}`, `POST /api/v1/schedules/{id}/run`,
  `GET /api/v1/schedules/{id}/runs`. Fehlercodes: `unknown_kind`,
  `invalid_cron`, `invalid_params`, `not_found`, `running`.
* **Compose-Update** (`core.compose-update`, Paket `internal/docker`):
  Parameter `project` (string, Pflicht; die Oberfläche bietet die bekannten
  Projektnamen an) und `prune` (bool, Default false). Der Handler sucht das
  Projekt in der Container-Liste, liest aus den Labels
  `com.docker.compose.project.config_files` (kommagetrennt),
  `….working_dir` und `….environment_file` und führt
  `docker compose -p <name> -f <datei>… --project-directory <dir>
  [--env-file <datei>…] pull --ignore-buildable`, dann `… up -d
  --remove-orphans` und mit `prune` zusätzlich `docker image prune -f` aus.
  Jede Ausgabezeile landet im Lauf-Protokoll; die Meldung fasst zusammen,
  wie viele Container neu erstellt wurden. Projekte ohne Config-Datei in
  den Labels (`updatable: false` in `GET /api/v1/docker/containers`) werden
  abgewiesen; je Projekt läuft höchstens ein Update gleichzeitig. Der
  Kommandoaufruf ist als `Runner` injizierbar, die Tests rufen nie Docker.
  Manuell: `POST /api/v1/docker/projects/{name}/update` (admin, Body
  optional `{"prune": true}`) läuft synchron mit 10 Minuten Zeitlimit und
  antwortet `{ok, log}`; ein gescheiterter Compose-Schritt antwortet 500
  `compose_failed` mit dem bis dahin gesammelten `log`, dazu `not_found`,
  `not_updatable` (400) und `running` (409).
* **Compose-Projekte bereitstellen** (`internal/docker/deploy.go`): Projekte
  aus der Oberfläche liegen unter `docker.compose_dir` (Standard
  `/srv/compose`, `config.yaml`) als `<dir>/<name>/compose.yaml` und
  optional `.env` (0600, nur root). Namen nach der Compose-Regel
  `^[a-z0-9][a-z0-9_-]{0,62}$`; Datei höchstens 512 KiB, `.env` 128 KiB,
  Zeilenenden werden vereinheitlicht. Ablauf: neue Dateien als
  `.compose.yaml.new`/`.env.new` schreiben, `docker compose … config
  --quiet` prüfen (abgelehnt → nichts gespeichert, 400 `invalid_compose`
  mit `log`), umbenennen, `up -d --remove-orphans` (20 Minuten Zeitlimit,
  gleiche Sperre wie Updates). Scheitert der Start eines **neuen** Projekts,
  nimmt der Kern es mit `down` zurück und löscht die Dateien, der Name ist
  wieder frei; ein **geändertes** Projekt behält die neuen Dateien zum
  Korrigieren. Ein Projekt gilt als *verwaltet* (`managed: true` in
  `GET /api/v1/docker/containers`), wenn seine einzige Config-Datei
  `<dir>/<name>/compose.yaml` ist (kein Symlink); verwaltete Projekte ohne
  Container erscheinen trotzdem in der Liste. Ein laufendes Projekt gleichen
  Namens aus einer anderen Datei wird nie übernommen (409 `exists`), und
  nur verwaltete Projekte lassen sich lesen, ändern und entfernen (sonst 400
  `not_managed`). API (admin): `POST /api/v1/docker/projects`
  `{name, compose, env}`, `GET|PUT /api/v1/docker/projects/{name}/compose`
  (`{compose, env}`), `DELETE /api/v1/docker/projects/{name}?volumes=1&files=1`
  (`down --remove-orphans [--volumes]`, mit `files` werden `compose.yaml`
  und `.env` gelöscht und das Verzeichnis nur, wenn es leer ist; Daten
  daneben bleiben). Antworten `{ok, log}`; Compose-Fehler 500
  `compose_failed` mit `log`.
* **Images** (`internal/docker/images.go`): `GET /api/v1/docker/images`
  liefert `{images:[{id, short_id, tags, repos, size, created, in_use,
  containers}], total_size, unused:{count,size}}`. *In Benutzung* heißt:
  ein Container, auch ein gestoppter, verweist per Image-ID oder über den
  Namen, mit dem er angelegt wurde, darauf. `DELETE
  /api/v1/docker/images/{id}` löscht ein ungenutztes Image Name für Name,
  dann per ID, nie mit `force` (409 `in_use`, 404 `not_found`); `POST
  /api/v1/docker/images/prune` entspricht `docker image prune -a`
  (`dangling=false`) und antwortet `{removed, reclaimed}`. Die
  Image-Zahl in `GET /api/v1/docker/info` ist die Länge dieser Liste.
* Go-API (vereinfacht):

  ```go
  s := scheduler.New(store, logger, scheduler.WithClock(c))
  s.Register(scheduler.Kind{Kind: "core.backup", …}, func(ctx context.Context, p json.RawMessage, log func(string)) error { … })
  s.Unregister("plugin.clamav.")      // Präfix
  s.Start(ctx)                        // Schleife bis ctx endet
  s.Create(scheduler.Spec{…}); s.RunNow(id); s.Runs(id)
  ```

## 7. Plugin-System

### 7.1 Modell

Ein Plugin ist ein Paket aus Manifest (`plugin.json`), ausführbarer Datei
und optionaler Oberfläche, installiert unter `/opt/simplenas/plugins/<id>/`.
Der Kern startet das Programm als **Kindprozess (root)**, übergibt
Umgebungsvariablen (7.5) und erwartet, dass es auf dem angegebenen
Unix-Socket das **Plugin-Protokoll v1** anbietet. Der Kern

* liefert die Oberfläche des Plugins aus (generisches Formular aus dem
  Manifest oder iframe auf die mitgelieferten statischen Dateien),
* leitet `/api/v1/plugins/<id>/api/*` nach Authentifizierung an das Plugin
  weiter (Reverse-Proxy),
* speichert und validiert die Einstellungen des Plugins nach dessen Schema,
* ruft Hooks auf (Freigabe-Fragmente, Events, Jobs, Install/Uninstall),
* überwacht Gesundheit und startet abgestürzte Plugins mit Backoff neu,
* bietet dem Plugin eine **Kern-API** auf `/run/simplenas/core.sock`
  (Freigaben, Mounts, Pakete, Units, Zeitpläne, Re-Render).

Plugins laufen bewusst als root: die geplanten Plugins (ClamAV mit
`vfs_virusfilter`, rclone-Synchronisation in Freigaben) brauchen das. Das
Manifest kann später `"user"` deklarieren; der Kern wird dann den Prozess
unter diesem Konto starten. Nur Administratoren können Plugins
installieren; Pakete werden per SHA-256 verifiziert.

### 7.2 Lebenszyklus und Zustände

```
            install                 enable                     disable
 (nicht da) ───────► installed ──────────────► running ◄──────────────► stopped
                        │  ▲                    │  ▲  (Crash → restarting, Backoff 1,2,4…60 s;
                        │  │ update             │  │   5 Crashes/10 min → error, kein Neustart)
                        │  └────────────────────┘  │
                        │        uninstall [--purge]│
                        └───────────────────────────┘
```

* **install**: Archiv prüfen (SHA-256), nach `<id>.new` entpacken,
  Manifest lesen und validieren, Anforderungen prüfen (Protokoll,
  Kern-Version, Architektur, Mindest-RAM, benötigte Kommandos), Verzeichnis
  tauschen (`<id>.prev` bleibt bis zum nächsten erfolgreichen Start),
  Eintrag in `plugins.json` mit `enabled:false`.
* **enable**: Prozess starten, Handshake (`GET /v1/manifest` innerhalb von
  10 s, `id`/`protocol` müssen zum Paket passen), Einstellungen pushen
  (`PUT /v1/settings`), einmalig `POST /v1/lifecycle/install` (idempotent,
  Ergebnis in `plugins.json` als `installed_hook: true`), Job-Arten beim
  Scheduler registrieren, Freigaben neu rendern wenn das Plugin
  `share_options` hat.
* **disable**: Job-Arten abmelden, SIGTERM, 10 s warten, SIGKILL,
  Freigaben neu rendern. Dateien und Einstellungen bleiben.
* **update**: wie install mit laufendem Plugin: stoppen, Verzeichnis
  tauschen, starten; scheitert der Handshake, wird `<id>.prev` zurückgedreht
  und das alte Plugin gestartet. Ein Install-Hook, der nach dem Handshake
  noch läuft (Pakete, Downloads), zählt als gestartet und löst keinen
  Rollback aus.
* **uninstall**: Plugin kurz starten (falls nötig) und
  `POST /v1/lifecycle/uninstall {"purge": bool}` aufrufen, stoppen,
  Paketverzeichnis, Socket, Units mit Marker `X-SimpleNAS-Plugin=<id>`
  entfernen; mit `--purge` auch Einstellungen, `data/`, Geheimnisse und
  die vom Plugin über die Kern-API installierten Pakete (`apt-get remove`).
  Zeitpläne des Plugins werden gelöscht.
* **Daemon-Start**: alle Plugins mit `enabled:true` werden gestartet.
  `uninstall.sh` ruft `simplenas plugin uninstall --all --purge` vor dem
  Entfernen des Binaries auf und räumt zusätzlich Verzeichnisse und
  markierte Units auf, falls der Aufruf scheitert.

### 7.3 Paketformat

`simplenas-plugin-<id>_<version>_linux-<arch>.tar.gz` enthält genau ein
Wurzelverzeichnis `<id>/` mit

```
<id>/plugin.json       Manifest (Pflicht)
<id>/bin/<programm>    ausführbar; Pfad steht im Manifest unter "exec"
<id>/ui/               optional, statische Dateien für den iframe-Modus (index.html)
<id>/LICENSE, README.md   optional
```

Grenzen: entpackt höchstens 500 MB, keine absoluten Pfade, kein `..`,
keine Symlinks nach außen, keine Gerätedateien. Neben dem Archiv liegt
`<archiv>.sha256` (Format von `sha256sum`); bei Installation aus dem
Katalog kommt die Prüfsumme aus dem Katalog, bei Upload aus einem zweiten
Formularfeld oder dem Archivnamen im Katalog.

### 7.4 Katalog

`update.plugin_catalog` zeigt auf ein JSON:

```json
{"plugins":[{"id":"clamav","name":"ClamAV","version":"0.1.0","description":{"de":"…","en":"…"},
  "homepage":"…","assets":{"linux-arm64":{"url":"https://…/simplenas-plugin-clamav_0.1.0_linux-arm64.tar.gz","sha256":"…"}},
  "requires":{"core":">=0.3.0","protocol":1}}]}
```

`GET /api/v1/plugins/catalog` liefert den Katalog mit `installed_version`
und `update_available` je Eintrag. `POST /api/v1/plugins/install {"id":"clamav"}`
installiert daraus; `{"url":"…","sha256":"…"}` installiert eine beliebige
Quelle; Upload geht über `POST /api/v1/plugins/upload` (multipart `package`,
optional `sha256`).

### 7.5 Manifest `plugin.json`

```json
{
  "id": "clamav",                       // ^[a-z][a-z0-9-]{1,31}$
  "name": "ClamAV",
  "version": "0.1.0",                   // Semver
  "protocol": 1,
  "exec": "bin/clamav-plugin",          // relativ zum Plugin-Verzeichnis
  "description": {"de": "Virenscanner für Freigaben", "en": "Antivirus for shares"},
  "homepage": "https://…",
  "requires": {
    "core": ">=0.3.0",                  // Semver-Constraint: >=, >, <, <=, =, ^, ~ und Bereiche mit Leerzeichen
    "arch": ["arm64", "amd64"],
    "min_memory_mb": 3072,
    "commands": ["systemctl"]           // müssen im PATH sein
  },
  "nav": {"label": {"de": "Virenscanner", "en": "Antivirus"}, "icon": "shield"},
  "ui": {"mode": "generic", "entry": "ui/index.html", "dashboard": false},  // mode: none | generic | iframe; dashboard: Kachel in der Übersicht (7.6)
  "settings": [
    {"key": "quarantine_dir", "type": "path", "label": {"de": "Quarantäne", "en": "Quarantine"},
     "default": "/srv/quarantine", "required": true, "help": {"de": "…", "en": "…"}},
    {"key": "api_token", "type": "password", "label": {"de": "…", "en": "…"}, "secret": true}
  ],
  "share_options": [
    {"key": "on_access", "type": "bool", "label": {"de": "Beim Zugriff scannen", "en": "Scan on access"}, "default": false}
  ],
  "jobs": [
    {"kind": "scan", "label": {"de": "Freigabe scannen", "en": "Scan share"},
     "params": [{"key": "share_id", "type": "share", "label": {"de": "Freigabe", "en": "Share"}, "required": true}]}
  ],
  "events": ["share.changed", "mount.changed", "user.deleted"]
}
```

Feldtypen für `settings`, `share_options` und Job-`params`:
`string | password | bool | int | select | path | text | share | mount`
(`share`/`mount` nur in Job-Params). `int` kennt `min`/`max`, `select`
braucht `options: [{value, label{de,en}}]`, `path` zeigt den Pfadwähler.
Werte mit `secret: true` liefert der Kern an die Oberfläche als `"••••••"`
und überschreibt sie nur, wenn ein neuer Wert gesendet wird.
`icon` ist ein Name aus einer festen Liste von lucide-Icons
(`puzzle` ist der Fallback).

### 7.6 Plugin-Protokoll v1 (vom Plugin angeboten)

HTTP/1.1 über den Unix-Socket aus `SIMPLENAS_PLUGIN_SOCKET`; JSON-Bodies;
Fehler als `{"error": "…", "code": "…"}`. Zeitlimits des Kerns: Handshake
10 s, Health 5 s, Hooks 15 s, Install/Uninstall 30 min, Jobs laut Zeitplan.

| Methode und Pfad | Zweck |
|------------------|-------|
| `GET /v1/manifest` | Manifest; `id`, `version`, `protocol` müssen zum Paket passen. |
| `GET /v1/health` | `{"status":"ok|degraded|error","message":"…","details":{…}}`. |
| `GET /v1/dashboard` | Nur bei `"ui": {"dashboard": true}`: Kachel für die Übersicht, `{"status":"ok|degraded|error","message":{…},"items":[{"label","value","detail","status":"ok|warn|error","icon"}]}` (Texte als `{"de","en"}`, höchstens 8 Werte, `icon` aus der Symbolliste). Zeitlimit 5 s; ohne Antwort fehlt die Kachel. |
| `PUT /v1/settings` | Kern pusht die vollständigen Einstellungen (nach Handshake und bei jeder Änderung). Antwort `204` oder `400 {"error","field"}` (dann speichert der Kern nicht). |
| `POST /v1/lifecycle/install` | Einmalige Einrichtung auf dem Host (Pakete über die Kern-API, Units, Konfigdateien). Idempotent. Antwort `{"ok":true,"log":"…"}`. |
| `POST /v1/lifecycle/uninstall` | `{"purge": bool}`; räumt auf, was `install` angelegt hat. |
| `POST /v1/hooks/share-config` | `{"share": {…}, "options": {…}}` → `{"smb": ["vfs objects = virusfilter", …]}`. Nur Zeilen `schlüssel = wert`; der Kern verwirft `path`, `[`-Abschnitte und Zeilenumbrüche. |
| `POST /v1/events` | `{"type":"share.changed","payload":{…}}`; Antwort `204`. |
| `POST /v1/jobs/run` | `{"kind":"scan","params":{…},"run_id":"…"}` → `{"ok":true,"message":"…","log":"…"}`. Synchron; der Kern setzt das Timeout des Zeitplans. |
| `ANY /v1/api/…` | Eigene API des Plugins. Der Kern leitet `/api/v1/plugins/<id>/api/…` hierher und setzt `X-SimpleNAS-User`, `X-SimpleNAS-Admin` (`true|false`), `X-SimpleNAS-Groups` (kommagetrennt). Nur Administratoren erreichen diese Route, es sei denn das Manifest setzt `"ui": {"users": true}`. |

Umgebung des Prozesses: `SIMPLENAS_PLUGIN_ID`, `SIMPLENAS_PLUGIN_DIR`,
`SIMPLENAS_PLUGIN_DATA_DIR` (`/var/lib/simplenas/plugins/<id>/data`),
`SIMPLENAS_PLUGIN_SECRETS_DIR` (`/etc/simplenas/plugins/<id>`),
`SIMPLENAS_PLUGIN_SOCKET`, `SIMPLENAS_CORE_SOCKET`, `SIMPLENAS_PLUGIN_TOKEN`,
`SIMPLENAS_PROTOCOL=1`, `SIMPLENAS_CORE_VERSION`, `SIMPLENAS_LOCALE`
(Standardsprache des Hosts, `de`/`en`). stdout/stderr landen im Log des
Kerns (Präfix `plugin.<id>`) und in einem Ringpuffer (`GET /api/v1/plugins/<id>/log`).

### 7.7 Kern-API für Plugins (vom Kern angeboten)

HTTP über `SIMPLENAS_CORE_SOCKET`, Header `Authorization: Bearer <SIMPLENAS_PLUGIN_TOKEN>`.
Der Token identifiziert das Plugin; es sieht nur eigene Einstellungen,
Zeitpläne und Pakete.

| Methode und Pfad | Zweck |
|------------------|-------|
| `GET /plugin/v1/info` | `{"core_version","plugin_id","locale"}`. |
| `GET /plugin/v1/shares` | Freigaben: `id, name, path, enabled, smb, nfs, mount_id, options` (nur die Optionen dieses Plugins). |
| `GET /plugin/v1/mounts` | Mounts: `id, mount_point, fstype, mounted, total, used`. |
| `POST /plugin/v1/shares/apply` | Samba/NFS neu rendern (ruft die Share-Hooks). |
| `GET /plugin/v1/settings` | Eigene Einstellungen (Klartext). |
| `POST /plugin/v1/packages` | `{"packages":["clamav-daemon"]}`: `apt-get install -y`, Eintrag in `installed-packages` und in `plugins.json` unter dem Plugin. Antwort `{"installed":[…],"already":[…]}`. |
| `PUT /plugin/v1/units/{name}` | `{"content":"[Unit]…"}`: schreibt `/etc/systemd/system/<name>` mit Marker `X-SimpleNAS-Plugin=<id>` im `[Unit]`-Abschnitt und `daemon-reload`. `name` muss auf `.service|.timer|.socket|.mount|.path` enden. |
| `POST /plugin/v1/units/{name}/{action}` | `start|stop|restart|enable|disable|reload`. Nur markierte Units oder Units aus `requires.units`. |
| `DELETE /plugin/v1/units/{name}` | nur markierte Units. |
| `GET /plugin/v1/schedules` · `POST` · `DELETE /{id}` | Zeitpläne der eigenen Job-Arten (zum Anlegen von Standard-Zeitplänen beim Install-Hook). |
| `POST /plugin/v1/log` | `{"level":"info","message":"…"}` – ergänzend zu stdout. |

### 7.8 Kern-API für die Oberfläche

| Methode und Pfad | Zweck |
|------------------|-------|
| `GET /api/v1/plugins` | Liste: `id, name, version, description, enabled, state (installed|starting|running|stopped|restarting|error|incompatible), health, nav, ui, has_settings, share_options, jobs, requirements {ok, problems[]}, update_available`. |
| `GET /api/v1/plugins/dashboard` | `{"tiles":[{plugin, name, nav, status, message, items}]}` der laufenden Plugins mit `ui.dashboard`, parallel abgefragt (Nicht-Administratoren nur Plugins mit `ui.users`). |
| `GET /api/v1/plugins/catalog` | Katalog mit Installationsstand. |
| `POST /api/v1/plugins/install` · `POST /api/v1/plugins/upload` | Installation (7.4). Antwort `202 {"task":"…"}`; Fortschritt über `GET /api/v1/plugins/tasks/{id}`. |
| `POST /api/v1/plugins/{id}/enable` · `/disable` · `/restart` | Lebenszyklus. |
| `DELETE /api/v1/plugins/{id}?purge=true` | Deinstallation. |
| `GET /api/v1/plugins/{id}` | Details inklusive Manifest. |
| `GET/PUT /api/v1/plugins/{id}/settings` | Einstellungen (Geheimnisse maskiert). |
| `GET /api/v1/plugins/{id}/log?tail=200` | Ringpuffer. |
| `ANY /api/v1/plugins/{id}/api/…` | Reverse-Proxy zum Plugin (7.6). |
| `GET /plugins/{id}/ui/…` | statische Dateien des Plugins (iframe). CSP erlaubt `frame-src 'self'`; `X-Frame-Options` wird für diese Pfade auf `SAMEORIGIN` gesetzt. |

`GET /api/v1/public/info` enthält zusätzlich `maintenance` (5.5) und die
Navigationseinträge aktivierter Plugins kommen aus `GET /api/v1/plugins`
(nur Administratoren, oder `ui.users: true`).

### 7.9 Freigabe-Optionen und smb.conf-Fragmente

* `shares.Share` und `shares.Spec` erhalten `plugins: {"<id>": {"on_access": true}}`.
  Der Share-Service validiert die Werte gegen die `share_options` aller
  **aktivierten** Plugins (Hook `PluginOptions.Validate`), unbekannte
  Plugin-Schlüssel bleiben erhalten (das Plugin könnte vorübergehend
  deaktiviert sein) und werden nicht gerendert.
* Beim Rendern ruft `shares.apply` den Hook `PluginOptions.Fragments(ctx, share)`;
  der Plugin-Manager fragt jedes laufende Plugin mit `share_options` nach
  `POST /v1/hooks/share-config` und bereinigt die Antwort. `samba.Share`
  bekommt dafür `Extra []string`. Antwortet ein Plugin nicht, fehlen seine
  Zeilen und der Kern protokolliert eine Warnung (die Freigabe bleibt
  erreichbar – *fail open*; ein Plugin kann in `/v1/health` darauf
  hinweisen).
* Die Freigabe-Oberfläche zeigt die Optionen aktivierter Plugins als
  eigenen Abschnitt im Editor.

### 7.10 Sicherheit

* Pakete nur per SHA-256-verifiziertem Archiv; Katalog nur über HTTPS.
* Manifest-IDs sind streng begrenzt und bestimmen alle Pfade; Entpacken
  prüft jeden Eintrag.
* Socket-Verzeichnisse 0700, Sockets 0600, Token zufällig je Start.
  Auch wenn Plugins heute als root laufen, sind Token und Dateirechte
  die Basis für spätere unprivilegierte Plugins.
* Der Reverse-Proxy leitet nur `/api/v1/plugins/<id>/api/…` weiter, entfernt
  Hop-by-Hop-Header und Client-Cookies und setzt die Identität nur über
  die `X-SimpleNAS-*`-Header.
* smb.conf-Fragmente werden gefiltert (keine `path`, `include`, `copy`,
  Abschnittsmarken, Steuerzeichen).

## 8. CLI-Erweiterungen

```
simplenas migrate [--plan] [--upgrade]
simplenas backup create [--reason TEXT] [--out DIR] | list | restore FILE [--with-ldap] | prune [--keep N]
simplenas update check | install [--version V] [--upgrade] | status | rollback   (startet install.sh wie die UI)
simplenas plugin list | install FILE|URL [--sha256 H] | enable ID | disable ID | uninstall ID [--purge] | uninstall --all [--purge]
simplenas schedule list | run ID
```

## 9. Oberfläche

* **Plugins** (`/plugins`): installierte Plugins mit Zustand, Health,
  Schalter, Einstellungen, Log, Entfernen; Katalog; Upload.
* **Plugin-Seite** (`/plugins/:id`): Health, generisches Formular aus dem
  Manifest oder iframe. Navigationseinträge entstehen aus `nav`.
* **Einstellungen → Update**: Version, letzte Prüfung, verfügbares Release
  mit Hinweis *Update* oder *Upgrade*, Knöpfe *Prüfen*, *Installieren*,
  *Archiv hochladen*, *Rollback*; Fortschritt aus der Statusdatei; Banner
  bei `maintenance`.
* **Freigabe-Editor**: Abschnitt für Plugin-Optionen.
* **Zeitpläne** (`/schedules`, Navigationseintrag mit Kalender-Uhr): alle
  Zeitpläne gruppiert nach Quelle (Kern, je Plugin, verwaist) mit Aufgabe,
  Cron (Vorgabe oder Ausdruck), Schalter *Aktiv*, nächstem und letztem
  Lauf, *Jetzt ausführen*, Bearbeiten, Löschen und einem Seitenpanel mit
  der Lauf-Historie samt Protokoll. Der Dialog *Neuer Zeitplan* zieht die
  Aufgaben aus `GET /api/v1/jobs` und rendert ihre Parameter mit dem
  Schema-Formular (für `core.compose-update` mit den Projektnamen als
  Vorschlagsliste); Cron-Vorgaben täglich 04:00, wöchentlich (So), monatlich
  (1.) oder eigener Ausdruck, dazu Zeitlimit und Schalter. Die reine Logik
  (Vorgaben, Gruppierung, Spec-Aufbau, Laufzustand) liegt in
  `web/src/lib/schedules.ts` mit vitest-Tests.
* **Docker**: je Compose-Projekt die Knöpfe *Aktualisieren* (Bestätigung
  mit Option *alte Images löschen*, Spinner, Protokoll im Dialog) und
  *Zeitplan* (legt den Zeitplan `core.compose-update` des Projekts an,
  ändert oder löscht ihn; zeigt nächsten Lauf und letztes Ergebnis). Die
  Compose-Dateien des Projekts stehen unter dem Projektnamen; Projekte ohne
  Compose-Datei in den Labels sind nicht aktualisierbar. *Compose-Datei
  bereitstellen* öffnet einen Dialog mit Projektname, `compose.yaml` und
  `.env` (je als Text oder aus einer Datei geladen); lehnt Compose die
  Datei ab, bleibt der Dialog offen und zeigt das Protokoll. Verwaltete
  Projekte haben zusätzlich *Bearbeiten* und *Entfernen* (Optionen Dateien
  und Volumes löschen), gestoppte verwaltete Projekte *Starten*. Die Kachel
  *Images* öffnet die Image-Übersicht (Größe, Alter, verwendende
  Container, ungenutzte zuerst) mit Löschen je Image und *Alle ungenutzten
  löschen*.
* **Übersicht**: unter den Kacheln für Speicher und Dienste je eine große
  Kachel pro Plugin mit `ui.dashboard` (`GET /api/v1/plugins/dashboard`,
  alle 15 Sekunden), Werte in einer Reihe, Link zur Plugin-Seite.
* **Plugin-Seiten** (iframe) werden in voller Höhe ihres Inhalts
  eingebettet; der sichtbare Ausschnitt geht als CSS-Variablen
  `--sn-viewport-top`/`--sn-viewport-height` an die Seite
  (`web/src/views/PluginView.vue`, docs/plugins.md §6).

## 10. Teststrategie

* **Go-Unit-Tests** für jedes neue Paket mit injizierten Abhängigkeiten:
  `version` (Tabellen), `migrate` (Ledger, Reihenfolge, Breaking-Schranke,
  Fehlerabbruch), `backup` (Roundtrip in temporären Wurzeln, Retention),
  `update` (Release-Parsing gegen `httptest`, Asset-Wahl, Prüfsummen,
  Entpacken mit Angriffsfällen, Statusdatei, Aufrufargumente des
  Launchers), `scheduler` (Cron, Fake-Clock, Überlappung, Timeout,
  Persistenz, Historie), `docker` (Label-Parsing, Compose-Argumente,
  Update-Schritte mit Fake-Runner, Sperre je Projekt, Bereitstellen und
  Entfernen in einem temporären Compose-Verzeichnis, Images gegen eine
  Fake-Engine auf einem Unix-Socket), `plugins` (Manifest-Validierung, Paketprüfung,
  Einstellungen inkl. Geheimnisse, Lebenszyklus mit In-Prozess-Plugin über
  das SDK auf einem temporären Socket, Proxy, Hooks, Kern-API mit
  Fake-apt/-systemctl, Fragment-Filter), `pluginsdk` (Protokoll-Routen,
  Host-Client), `shares`/`samba` (Optionen, `Extra`).
* **Frontend**: `vue-tsc` und `vitest` für Hilfslogik (Schema-Formular,
  Versionsanzeige, Update-Zustand, Icon-Zuordnung, Zeitpläne: Cron-Vorgaben,
  Gruppierung, Spec-Aufbau, Laufzustand).
* **Skripte**: `bash -n` und `shellcheck` für `install.sh`/`uninstall.sh`
  (`make lint`), Hardware-Durchläufe nach [testing.md](testing.md).
* **Beispiel-Plugin** `plugins/example` (Go, SDK) dient als Vorlage, als
  Testobjekt und als Nachweis für Proxy, Einstellungen, Job und
  Freigabe-Option.

## 11. Entscheidungen und bekannte Grenzen

* Plugins als externe Prozesse (Entscheidung vom 14.12.2026) statt
  einkompilierter Module: unabhängige Updates und Sprachfreiheit gegen
  mehr Beweglichkeit im Protokoll. Das Protokoll ist versioniert; der Kern
  nennt in `GET /api/v1/public/info` die unterstützten Versionen.
* Plugins laufen als root (siehe 7.1). Das Modul-Pfad-Thema des Go-SDK
  (`simplenas/pkg/pluginsdk`) löst sich mit dem Umzug des Repositories
  auf GitHub, wenn der Modulpfad `github.com/<owner>/simplenas` wird;
  bis dahin binden externe Plugins das SDK per `replace` ein.
* Der Scheduler holt verpasste Läufe nicht nach.
* `install.sh --update` läuft über `systemd-run`; ohne systemd gibt es
  keinen Update-Knopf (CLI funktioniert weiter).
* Der Kern unterstützt genau eine Protokollversion je Release; beim
  Erhöhen bleibt die alte Version mindestens ein Minor-Release lang
  unterstützt.
