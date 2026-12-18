# SimpleNAS – Release erstellen

Kurzanleitung für ein Kern-Release. Die Hintergründe stehen in
[architecture.md](architecture.md), Abschnitte 4 und 5.

## 1. Taggen

Versionen sind Semver-Tags mit `v`-Präfix; Vorabversionen bekommen `-rc.N`.

```bash
git tag v0.3.0            # oder v0.3.0-rc.1
git push origin v0.3.0
```

`make release` liest die Version mit `git describe --tags --always --dirty`.
`install.sh` nimmt aus einem Checkout das Binary in `build/` und warnt, wenn
es nicht zum Quellstand passt; nach Änderungen also erst `make release`.
Ohne Tag (oder mit lokalen Änderungen) entsteht ein Entwicklungsstand wie
`v0.2.0-4-gabcdef0-dirty`; der ist für Tests auf dem Pi gut, aber kein
Release.

## 2. Bauen

```bash
make release
```

Ergebnis in `build/`:

| Datei | Inhalt |
|-------|--------|
| `simplenas-linux-arm64` | das Binary (für `make deploy` aus dem Checkout) |
| `simplenas_v0.3.0_linux-arm64.tar.gz` | Release-Archiv |
| `SHA256SUMS` | `sha256sum`-Zeilen aller Archive in `build/` |

Das Archiv enthält genau ein Wurzelverzeichnis:

```
simplenas-v0.3.0/
  simplenas               Binary (arm64, Oberfläche eingebettet)
  install.sh              Installer und Update-Pfad
  uninstall.sh
  scripts/simplenas.service
  VERSION                 "v0.3.0"
  README.md, README.en.md
  docs/
```

`internal/update` prüft beim Einspielen: nur dieses eine Wurzelverzeichnis,
keine absoluten Pfade, kein `..`, keine Symlinks nach außen, keine
Gerätedateien, entpackt höchstens 200 MB.

## 3. GitHub Release anlegen

1. Release zum Tag anlegen (Titel z. B. `SimpleNAS v0.3.0`).
2. Assets hochladen: `simplenas_v0.3.0_linux-arm64.tar.gz` und `SHA256SUMS`.
   Die Namen müssen exakt so bleiben – der Kern sucht
   `simplenas_<tag>_linux-<arch>.tar.gz` und `SHA256SUMS`.
3. Für ein **Upgrade** (mindestens eine Migration ist `Breaking: true`
   oder die Major-Version wechselt) steht im Release-Text eine eigene Zeile

   ```
   Breaking: yes
   ```

   (Groß-/Kleinschreibung egal, auch `**Breaking:** yes`). Die Oberfläche
   zeigt dann *Upgrade* statt *Update*, verlangt eine Bestätigung und
   `update.auto_install` spielt dieses Release nie automatisch ein.
4. „Pre-release“ ankreuzen, wenn es ein `-rc` ist: nur Hosts mit
   `channel: prerelease` sehen es.
5. Entwürfe (Drafts) werden ignoriert.

## 4. Konfiguration auf dem Host

```yaml
update:
  source: github            # github | none (kein Check, kein Installieren aus der Oberfläche)
  github_repo: owner/repo
  channel: stable           # stable | prerelease
  check: true               # Job core.update-check (Zeitplan im Scheduler)
  auto_install: false       # Updates (nie Upgrades) sofort einspielen
```

## 5. Was `install.sh --update` tut

Alle Wege – `make deploy`, `simplenas update install`, der Knopf in der
Oberfläche, ein hochgeladenes Archiv – laufen durch dasselbe Skript.
Liegen `/etc/simplenas/config.yaml` und `/opt/simplenas/bin/simplenas` (bis
v0.3.3: `/usr/local/bin/simplenas`) vor,
läuft `install.sh` ohne Optionen automatisch im Update-Modus und sagt das.

1. **Versionen**: neues Binary aus `build/simplenas-linux-arm64` (Checkout)
   oder `simplenas` neben dem Skript (Archiv); gleiche oder ältere Version
   nur mit `--force`.
2. **Planung**: `<neu> migrate --plan`. Exit 3 heißt *breaking* – ohne
   `--upgrade` endet das Skript mit Status `upgrade_required` (Exit 3).
3. **Backup** mit dem alten Binary (`backup create --reason update`), Pfad
   in `/var/lib/simplenas/update/last-backup`. Ein altes Binary ohne
   `backup`-Befehl führt nur zu einer Warnung.
4. **Pakete** (idempotent). Docker und ZFS nur, wenn der Host
   damit eingerichtet ist (architecture.md, Abschnitt 5.2).
5. **Binary**: Eine Installation bis v0.3.3 zieht zuerst nach
   `/opt/simplenas` um (architecture.md, Abschnitt 5.2). Dann `simplenas` →
   `simplenas.prev`, neues Binary aktiv.
6. **Host-Konfiguration**: dieselben idempotenten Schritte wie bei der
   Installation – ohne Rückfragen, ohne neues `ldap.secret`, ohne
   Notfall-Admin-Passwort, ohne Übernahme lokaler Konten, ohne
   WLAN/Bluetooth-Abschaltung (die gibt es nur bei `--repair`).
7. **Migrationen**: `simplenas migrate [--upgrade]`.
8. **Neustart** und bis zu 30 s auf `GET /api/v1/public/info` warten.
   Antwortet der Dienst nicht, rollt das Skript selbst zurück und meldet
   `failed`. Dasselbe passiert bei jedem anderen Abbruch ab Schritt 5.
9. Status `done`.

Mit `--status-file PATH` schreibt das Skript nach jedem Schritt die
JSON-Statuszeile aus Abschnitt 5.3 der Architektur; die Oberfläche benutzt
`/var/lib/simplenas/update/status.json` und zeigt die Phase an. Das Log ist
immer `/var/log/simplenas-install.log`.

Auf jedem Lauf legt `install.sh` Kopien von sich, `uninstall.sh` und der
Unit-Datei unter `/opt/simplenas/` ab, damit Rollback und
Deinstallation aus der Oberfläche ohne das Archiv funktionieren.

## 6. Rollback

```bash
sudo simplenas update rollback                      # startet install.sh --rollback in simplenas-update.service
sudo /opt/simplenas/install.sh --rollback               # dasselbe von Hand
```

Rollback stoppt den Dienst, setzt `simplenas.prev` wieder ein (das ersetzte
Binary bleibt als `simplenas.failed` liegen), spielt `etc/simplenas/**` und
`var/lib/simplenas/**` aus dem Archiv in `update/last-backup` zurück (ohne
`ldap.ldif`), schreibt die Unit-Datei neu und startet den Dienst. Status:
`rolled_back`. Die Oberfläche bietet den Knopf nur an, wenn `simplenas.prev`
und das Backup des letzten Updates existieren.

Das LDAP-Verzeichnis gehört nicht zum automatischen Rollback; bei Bedarf:
`sudo simplenas backup restore <Archiv> --with-ldap` (stoppt slapd, lädt den
Dump mit `slapadd`, startet slapd).
