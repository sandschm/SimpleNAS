# Plugins für SimpleNAS schreiben

Ein Plugin ist ein eigenständiges Programm, das der SimpleNAS-Kern startet,
überwacht und über ein kleines HTTP/JSON-Protokoll auf einem Unix-Socket
anspricht. Plugins bringen Einstellungen, planbare Jobs, Freigabe-Optionen,
eine eigene API und optional eine eigene Seite mit. Die Architektur dahinter
steht in [architecture.md](architecture.md), Abschnitt 7; dieses Dokument
ist die Anleitung. Das Referenz-Plugin liegt unter
[`plugins/example`](../plugins/example); ein vollständiges Plugin mit eigener
Seite, eigener API, Paketinstallation über die Kern-API und selbst verwalteten
Zeitplänen ist [`plugins/cloud-sync`](../plugins/cloud-sync);
[`plugins/clamav`](../plugins/clamav) zeigt Freigabe-Optionen mit
smb.conf-Zeilen, eigene systemd-Units, Events und einen langen Install-Hook.

## 1. In fünf Minuten: ein Plugin mit dem Go-SDK

```go
package main

import (
	"context"
	"log"

	"simplenas/pkg/pluginapi"
	"simplenas/pkg/pluginsdk"
)

type hello struct{}

func (hello) Manifest() pluginapi.Manifest {
	return pluginapi.Manifest{
		ID: "hello", Name: "Hello", Version: "0.1.0", Protocol: pluginapi.Protocol,
		Exec:        "bin/hello",
		Description: pluginapi.Text{"de": "Sagt Hallo.", "en": "Says hello."},
		Nav:         &pluginapi.Nav{Label: pluginapi.Text{"de": "Hallo", "en": "Hello"}, Icon: "puzzle"},
		Settings: []pluginapi.Field{
			{Key: "name", Type: pluginapi.FieldString, Label: pluginapi.Text{"de": "Name", "en": "Name"}, Default: "Welt"},
		},
	}
}

func (hello) Health(context.Context) pluginapi.Health { return pluginapi.Health{Status: pluginapi.HealthOK} }

func main() { log.Fatal(pluginsdk.Serve(context.Background(), hello{})) }
```

Mehr braucht ein Plugin nicht: `Serve` liest die Umgebung, legt das
Arbeitsverzeichnis an, lauscht auf dem Socket und beantwortet Manifest,
Health und die Einstellungen (ein Plugin ohne `SettingsReceiver` nimmt jede
Einstellung an). Weil das Manifest ein Settings-Schema hat, zeigt die
Oberfläche automatisch ein Formular (`ui.mode` ist dann `generic`).

Fähigkeiten kommen durch kleine Interfaces dazu, die der Plugin-Typ
zusätzlich erfüllt:

| Interface | Methode | Wofür |
|-----------|---------|-------|
| `SettingsReceiver` | `ApplySettings(ctx, map[string]any) error` | Einstellungen entgegennehmen; `*pluginapi.FieldError` zurückgeben, um einen Wert abzulehnen (der Kern speichert dann nicht). |
| `Installer` | `Install(ctx, log)` / `Uninstall(ctx, purge, log)` | Einmalige Host-Einrichtung (Pakete, Units, Konfigurationsdateien) und Rückbau. Beide müssen idempotent sein. |
| `ShareConfigurer` | `ShareConfig(ctx, share, options) ([]string, error)` | smb.conf-Zeilen für eine Freigabe liefern (z. B. `vfs objects = virusfilter`). |
| `EventHandler` | `HandleEvent(ctx, event) error` | `share.changed`, `mount.changed`, `user.deleted` verarbeiten (nur die im Manifest abonnierten). |
| `JobRunner` | `RunJob(ctx, kind, params, log) (message, error)` | Die im Manifest deklarierten Job-Arten ausführen; der Kern ruft synchron mit dem Timeout des Zeitplans. |
| `APIHandler` | `API() http.Handler` | Eigene Endpunkte unter `/api/v1/plugins/<id>/api/…`; `pluginsdk.Identity(r)` liefert Benutzer, Admin-Flag und Gruppen. |

Für Zugriffe auf den Kern gibt es `pluginsdk.NewHost(env)` mit `Info`,
`Shares`, `Mounts`, `ApplyShares`, `Settings`, `InstallPackages`,
`WriteUnit`/`UnitAction`/`DeleteUnit`, `Schedules`/`CreateSchedule`/`DeleteSchedule`
und `Log`. Pakete immer über `InstallPackages` installieren: so landen sie in
`/etc/simplenas/installed-packages`, und `uninstall.sh` beziehungsweise
`simplenas plugin uninstall --purge` räumen sie wieder weg.

Das SDK-Modul heißt heute `simplenas/pkg/pluginsdk`. Bis das Repository
auf GitHub liegt (und damit einen `go get`-fähigen Modulpfad hat), bindet
ein externes Plugin-Repository das SDK per `replace simplenas => ../simplenas`
in seiner `go.mod` ein. Plugins im Repository selbst (wie `plugins/example`)
importieren es direkt.

## 2. Das Manifest

`plugin.json` beschreibt das Plugin vollständig; der Kern liest es beim
Installieren aus dem Paket und vergleicht es beim Start mit
`GET /v1/manifest`. Beide müssen in `id`, `version` und `protocol`
übereinstimmen. Das Beispiel-Plugin erzeugt die Datei deshalb aus dem
Programm heraus (`simplenas-plugin-example manifest`), damit nichts
auseinanderläuft.

```json
{
  "id": "clamav",
  "name": "ClamAV",
  "version": "0.1.0",
  "protocol": 1,
  "exec": "bin/clamav-plugin",
  "description": {"de": "…", "en": "…"},
  "requires": {"core": ">=0.3.0", "arch": ["arm64", "amd64"], "min_memory_mb": 3072, "commands": ["systemctl"]},
  "nav": {"label": {"de": "Virenscanner", "en": "Antivirus"}, "icon": "shield"},
  "ui": {"mode": "generic"},
  "settings": [ … ],
  "share_options": [ … ],
  "jobs": [ … ],
  "events": ["share.changed"]
}
```

Regeln, die der Kern prüft (`pluginapi.ParseManifest`):

* `id`: `^[a-z][a-z0-9-]{1,31}$`; bestimmt alle Pfade (`/usr/lib/simplenas/plugins/<id>`,
  `/var/lib/simplenas/plugins/<id>/data`, `/etc/simplenas/plugins/<id>`,
  `/run/simplenas/plugins/<id>.sock`) und das Wurzelverzeichnis des Pakets.
* `version`: Semver. `protocol`: aktuell `1`. `exec`: relativer Pfad im Paket.
* `requires.core` ist ein Versions-Constraint (`>=0.3.0`, `^0.3.0`,
  `>=0.3.0 <1.0.0`); ein Entwicklungs-Kern (`dev`, Commit-Hash) erfüllt jeden
  Constraint. `arch` nutzt Go-Namen (`arm64`, `amd64`). `min_memory_mb`
  vergleicht mit dem gesamten RAM. `commands` müssen im `PATH` liegen.
  Nicht erfüllte Anforderungen verhindern Installation und Aktivierung.
* Felder (`settings`, `share_options`, Job-`params`) haben `key`
  (`^[a-z][a-z0-9_]{0,39}$`), `type`, `label` (mindestens eine Sprache),
  optional `help`, `required`, `default`, `secret`, `options`, `min`, `max`.
  Typen: `string`, `password`, `bool`, `int`, `select`, `path`, `text`;
  nur in Job-Params zusätzlich `share` und `mount` (die Oberfläche zeigt eine
  Auswahl bestehender Objekte). `secret` ist nur für `string`, `password`,
  `text` erlaubt; solche Werte erreichen den Browser als `••••••`.
* `ui.mode`: `none` (nur Liste), `generic` (Formular aus `settings`),
  `iframe` (eigene Seite aus `ui/` im Paket, Einstieg `ui.entry`, Standard
  `ui/index.html`). `ui.users: true` erlaubt auch Nicht-Administratoren die
  Seite und die weitergeleitete API. `ui.dashboard: true` gibt dem Plugin
  eine Kachel in der Übersicht (§6).
* `nav.icon` ist ein Name aus der festen Liste der Oberfläche (`puzzle`,
  `shield`, `shield-check`, `cloud`, `cloud-upload`, `refresh-cw`, `clock`,
  `hard-drive`, `database`, `folder-sync`, `bug`, `lock`, `bell`, `activity`,
  `server`, `package`, `globe`, `wifi`, `camera`, `music`, `film`, `image`,
  `book`, `mail`, `key`, `search`, `zap`, `download`, `archive`, `folder`);
  unbekannte Namen fallen auf `puzzle` zurück. Dieselben Namen gelten für
  die Werte einer Übersichtskachel.
* `events`: `share.changed`, `mount.changed`, `user.deleted`.

## 3. Lebenszyklus aus Plugin-Sicht

1. **Start.** Der Kern startet `exec` als Kindprozess (root) mit den
   Umgebungsvariablen `SIMPLENAS_PLUGIN_ID`, `SIMPLENAS_PLUGIN_DIR`,
   `SIMPLENAS_PLUGIN_DATA_DIR`, `SIMPLENAS_PLUGIN_SECRETS_DIR`,
   `SIMPLENAS_PLUGIN_SOCKET`, `SIMPLENAS_CORE_SOCKET`, `SIMPLENAS_PLUGIN_TOKEN`,
   `SIMPLENAS_PROTOCOL`, `SIMPLENAS_CORE_VERSION`, `SIMPLENAS_LOCALE`.
   Innerhalb von 10 Sekunden muss `GET /v1/manifest` auf dem Socket
   antworten.
2. **Einstellungen.** Direkt nach dem Handshake kommt `PUT /v1/settings`
   mit den vollständigen, bereits validierten Werten (Defaults aufgefüllt,
   Geheimnisse im Klartext). Danach bei jeder Änderung erneut. Ein Plugin
   verlässt sich nicht auf eine eigene Kopie: der Kern ist die Quelle.
3. **Install-Hook.** Beim ersten erfolgreichen Start (und nach jedem Update)
   ruft der Kern einmal `POST /v1/lifecycle/install`. Hier werden Pakete
   installiert, Units geschrieben, Standard-Zeitpläne angelegt. Scheitert
   der Hook, bleibt das Plugin im Zustand `error`; der nächste Start
   versucht es erneut. Deshalb: idempotent schreiben. Der Hook darf dauern
   (Zeitlimit 30 Minuten): Aktivieren und Aktualisieren warten 15 Sekunden
   auf den Zustand `running` und kehren danach auch dann erfolgreich zurück,
   wenn der Hook noch läuft. Das Plugin zeigt bis zu dessen Ende den Zustand
   `starting` mit dem Hinweis `installing`, und ein Update wird währenddessen
   nicht zurückgerollt.
4. **Betrieb.** Health alle 30 Sekunden (gecacht), Hooks und Jobs nach
   Bedarf. stdout/stderr landen im Log des Kerns und im Plugin-Log der
   Oberfläche. Stürzt der Prozess ab, startet der Kern ihn mit Backoff
   neu; nach fünf Abstürzen in zehn Minuten gibt er auf (Zustand `error`,
   Administrator aktiviert neu).
5. **Stop.** SIGTERM, zehn Sekunden Zeit, dann SIGKILL. `pluginsdk.Serve`
   behandelt das Signal und beendet den Server sauber.
6. **Deinstallation.** `POST /v1/lifecycle/uninstall {"purge": bool}`;
   anschließend entfernt der Kern Paketverzeichnis, Socket, markierte
   Units, Zeitpläne und bei `purge` Einstellungen, Daten, Geheimnisse und
   die über die Kern-API installierten Pakete.

## 4. Freigabe-Optionen

Deklariert ein Plugin `share_options`, zeigt der Freigabe-Editor sie als
eigenen Abschnitt, und der Kern speichert die Werte an der Freigabe unter
`plugins.<id>`. Beim Rendern von smb.conf fragt der Kern jedes laufende
Plugin mit Optionen per `POST /v1/hooks/share-config` und fügt die
zurückgegebenen Zeilen in den Freigabe-Abschnitt ein:

* Nur `schlüssel = wert`. Der Kern verwirft `path`, `include`, `copy`,
  `valid users`, `write list`, `read only`, `force user` und andere
  Kern-Schlüssel, Abschnittsmarken, Kommentare und Steuerzeichen; verworfene
  Zeilen stehen im Plugin-Log.
* `vfs objects = …` wird nicht überschrieben, sondern **gemischt**: die
  Module des Plugins stehen vor den Kern-Modulen (`catia fruit
  streams_xattr recycle`), damit zum Beispiel `virusfilter` jeden Zugriff
  zuerst sieht.
* Antwortet ein Plugin nicht, fehlen seine Zeilen (*fail open*). Ein
  Plugin, dessen Schutz kritisch ist, meldet das über `/v1/health`.
* Nach Aktivieren, Deaktivieren und Einstellungsänderungen eines Plugins
  mit Freigabe-Optionen rendert der Kern alle Freigaben neu; ein Plugin
  kann das auch selbst anstoßen (`Host.ApplyShares`).

## 5. Jobs und Zeitpläne

Job-Arten aus dem Manifest registriert der Kern beim Scheduler als
`plugin.<id>.<kind>`. Administratoren legen Zeitpläne dafür an (API
`/api/v1/schedules`, Oberfläche folgt); ein Plugin kann im Install-Hook
Standard-Zeitpläne über `Host.CreateSchedule` anlegen (nur eigene Arten).
Zur Laufzeit ruft der Kern `POST /v1/jobs/run {"kind","params","run_id"}`
und wartet synchron; das Timeout des Zeitplans (Standard 120 Minuten)
begrenzt den Aufruf. Die Antwort `{"ok","message","log"}` erscheint in der
Lauf-Historie. Lange Läufe schreiben Fortschritt am besten per `log`.

## 6. Eigene Seite und eigene API

* `ui.mode: iframe` zeigt `ui/index.html` aus dem Paket in einem iframe der
  Oberfläche (gleicher Origin, Sitzungscookie gilt). Die Seite spricht mit
  `/api/v1/plugins/<id>/api/…`; der Kern prüft die Sitzung, entfernt
  Cookies und setzt `X-SimpleNAS-User`, `X-SimpleNAS-Admin`,
  `X-SimpleNAS-Groups`. Schreibende Aufrufe (alles außer `GET`) brauchen
  wie die ganze API den Header `X-CSRF-Token`; das Token holt die Seite mit
  `GET /api/v1/auth/me` (Feld `csrf`), siehe `plugins/cloud-sync/ui/app.js`.
  Inline-Skripte sind in Plugin-Seiten erlaubt, externe Quellen nicht
  (CSP `default-src 'self'`).
* Die Seite erbt kein Design: `color-scheme: light dark` und transparenter
  Hintergrund fügen sich am besten ein (siehe Beispiel).
* Die Oberfläche zeigt den iframe **in voller Höhe seines Inhalts** (sie
  misst `body`); gescrollt wird nur das Browserfenster, die Seite selbst hat
  keinen Scrollbalken. Deshalb beziehen sich `100vh` und `position: fixed`
  in der Seite auf ihre ganze Länge, nicht auf das, was man sieht. Den
  sichtbaren Ausschnitt setzt die Oberfläche als CSS-Variablen auf das
  Wurzelelement der Seite und hält sie beim Scrollen aktuell:
  `--sn-viewport-top` (Abstand vom Seitenanfang) und `--sn-viewport-height`.
  Dialoge, Seitenleisten und Meldungen positionieren sich damit, etwa
  `.overlay { position: absolute; top: var(--sn-viewport-top, 0px);
  height: var(--sn-viewport-height, 100vh); }` (siehe
  `plugins/clamav/ui/style.css`). Der `body` darf nicht auf `100vh` oder
  `height: 100%` festgelegt sein, sonst wächst die Seite nicht mit.
* **Kachel in der Übersicht.** Mit `ui.dashboard: true` fragt der Kern das
  laufende Plugin alle 15 Sekunden (solange die Übersicht offen ist) nach
  `GET /v1/dashboard` und zeigt die Antwort als große Kachel mit Name,
  Symbol und Link zur Plugin-Seite. Die Antwort:
  `{"status":"ok|degraded|error","message":{…},"items":[{"label":{…},"value":{…},"detail":{…},"status":"ok|warn|error","icon":"…"}]}`.
  Texte sind wie im Manifest `{"de":…,"en":…}` (`pluginapi.Plain` für
  Zahlen), höchstens acht Werte, `status` färbt Plakette und Symbole.
  Mit dem Go-SDK genügt die Methode
  `Dashboard(ctx) pluginapi.DashboardTile` (Interface
  `pluginsdk.Dashboarder`). Antwortet ein Plugin nicht innerhalb von fünf
  Sekunden, fehlt seine Kachel; Nicht-Administratoren sehen nur Kacheln von
  Plugins mit `ui.users`. Beispiel: `plugins/clamav/dashboard.go`.
* Ohne eigene Seite reicht `ui.mode: generic`; das Formular entsteht aus
  dem Settings-Schema, die Jobs werden darunter aufgelistet.

## 7. Paketieren, installieren, aktualisieren

Ein Paket ist `simplenas-plugin-<id>_<version>_linux-<arch>.tar.gz` mit genau
einem Wurzelverzeichnis `<id>/`:

```
<id>/plugin.json
<id>/bin/<programm>        (ausführbar; Manifest "exec")
<id>/ui/index.html         (optional)
<id>/README.md, LICENSE    (optional)
```

Daneben `<paket>.sha256` (Ausgabe von `sha256sum`). Für Plugins im
Repository macht `make plugin-<id>` beides (`make plugin-example`,
`make plugin-cloud-sync`, `make plugin-clamav`; `make plugins` baut alle).
Die Version steht in der Variablen `Version` in `plugins/<id>/main.go`;
das Manifest meldet sie, und der Paketname folgt ihr
(`PLUGIN_VERSION=x.y.z` überschreibt sie für einen Bau). Grenzen: 500 MB
entpackt, 200 MB Download, keine absoluten Pfade, kein `..`, Symlinks nur
innerhalb des Pakets, keine Gerätedateien.

Installieren:

* Oberfläche → Plugins → *Archiv hochladen* (Prüfsumme optional) oder aus
  dem Katalog (`update.plugin_catalog` in `config.yaml`).
* CLI: `simplenas plugin install DATEI|URL [--sha256 HEX]`, dann
  `simplenas plugin enable <id>`. Läuft der Daemon, spricht die CLI mit ihm;
  sonst arbeitet sie offline auf den Dateien.

Aktualisieren = dasselbe Paket in neuer Version installieren. Der Kern
stoppt das Plugin, tauscht das Verzeichnis (`<id>.prev` bleibt), startet
neu und ruft den Install-Hook erneut. Startet die neue Version nicht
(Handshake scheitert), stellt der Kern die alte wieder her. Ein Plugin, das
sein Datenformat ändert, migriert seine Daten im Install-Hook oder beim
Start selbst und hält dafür eine eigene Versionsnummer in `data/`.

Katalog-Format (`plugins.json`):

```json
{"plugins":[{"id":"clamav","name":"ClamAV","version":"0.1.0","description":{"de":"…","en":"…"},
  "homepage":"https://…","assets":{"linux-arm64":{"url":"https://…/simplenas-plugin-clamav_0.1.0_linux-arm64.tar.gz","sha256":"…"}},
  "requires":{"core":">=0.3.0","protocol":1}}]}
```

## 8. Testen

* **Unit-Tests ohne Kern:** `pluginsdk.Handler(plugin, env)` ist ein
  `http.Handler`; mit `httptest` lassen sich Manifest, Settings, Hooks und
  Jobs direkt testen (siehe `pkg/pluginsdk/sdk_test.go`). Für die Kern-API
  genügt ein `httptest.Server` auf einem Unix-Socket, gegen den
  `pluginsdk.NewHost` spricht.
* **Integration mit dem Kern ohne Prozess:** `internal/plugins/manager_test.go`
  startet Plugins über einen Fake-Launcher in-process. Das gleiche Muster
  eignet sich für eigene Plugins, die im Repository liegen.
* **Auf dem Gerät:** Paket bauen, per CLI installieren und aktivieren,
  `simplenas plugin list`, Plugin-Log in der Oberfläche, `journalctl -u
  simplenas` (Ausgaben erscheinen mit Präfix `plugin.<id>`).

## 9. Protokoll ohne SDK (andere Sprachen)

Der Vertrag ist reines HTTP/JSON über den Unix-Socket aus
`SIMPLENAS_PLUGIN_SOCKET`. Ein Plugin muss antworten auf:

```
GET  /v1/manifest                 → Manifest-JSON
GET  /v1/health                   → {"status":"ok|degraded|error","message":"…","details":{…}}
GET  /v1/dashboard                → {"status":"…","message":{…},"items":[…]}   (nur mit ui.dashboard, §6)
PUT  /v1/settings                 → 204, oder 400 {"error":"…","field":"key"}
POST /v1/lifecycle/install        → {"ok":true,"log":"…"}
POST /v1/lifecycle/uninstall      ← {"purge":true}            → {"ok":true,"log":"…"}
POST /v1/hooks/share-config       ← {"share":{…},"options":{…}} → {"smb":["key = value",…]}
POST /v1/events                   ← {"type":"…","payload":{…}} → 204
POST /v1/jobs/run                 ← {"kind":"…","params":{…},"run_id":"…"} → {"ok":true,"message":"…","log":"…"}
ANY  /v1/api/…                    → eigene API (Header X-SimpleNAS-User/-Admin/-Groups)
```

Zum Kern spricht es über `SIMPLENAS_CORE_SOCKET` mit
`Authorization: Bearer $SIMPLENAS_PLUGIN_TOKEN`:

```
GET  /plugin/v1/info · /shares · /mounts · /settings · /schedules
POST /plugin/v1/shares/apply · /packages {"packages":[…]} · /schedules {…} · /log {"level","message"}
PUT  /plugin/v1/units/<name> {"content":"…"}   POST /plugin/v1/units/<name>/<start|stop|restart|enable|disable|reload>
DELETE /plugin/v1/units/<name> · /plugin/v1/schedules/<id>
```

Beispiel mit `curl` aus einem Plugin-Prozess heraus:

```bash
curl -s --unix-socket "$SIMPLENAS_CORE_SOCKET" -H "Authorization: Bearer $SIMPLENAS_PLUGIN_TOKEN" http://core/plugin/v1/shares
```

Die vollständigen JSON-Formen stehen in `pkg/pluginapi/pluginapi.go`
(als Go-Typen mit JSON-Tags) und in architecture.md §7.6/7.7.

## 10. Checkliste vor dem Veröffentlichen

- [ ] Manifest validiert (`pluginapi.ParseManifest` oder `simplenas plugin install` lokal).
- [ ] `install`/`uninstall` sind idempotent und räumen alles weg, was sie anlegen; Pakete nur über die Kern-API.
- [ ] Geheimnisse liegen in `SIMPLENAS_PLUGIN_SECRETS_DIR` (0700) oder in `secret`-Feldern, nie im Log.
- [ ] Health meldet `degraded`/`error`, wenn der Dienst dahinter nicht läuft.
- [ ] Jobs respektieren `ctx` (Timeout) und schreiben Fortschritt ins Log.
- [ ] smb.conf-Fragmente beschränken sich auf eigene Parameter (`modul:option`) und `vfs objects`.
- [ ] Deutsche und englische Texte in `label`, `help`, `description`.
- [ ] Paket mit `.sha256` veröffentlicht, `requires` ehrlich gesetzt (RAM, Architektur, Kern-Version).
