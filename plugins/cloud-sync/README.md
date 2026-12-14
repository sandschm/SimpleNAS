# Cloud-Sync-Plugin (rclone)

Synchronisiert Freigaben und Ordner des NAS mit Cloud-Speichern über
[rclone](https://rclone.org): S3-kompatible Dienste (AWS, MinIO, Wasabi,
Cloudflare R2, …), Backblaze B2, Azure Blob, WebDAV/Nextcloud/ownCloud, SFTP,
FTP(S), SMB, Google Drive, OneDrive, Dropbox, pCloud, Box, Yandex, MEGA,
verschlüsselte Remotes (`crypt`) und über den Typ „Eigener rclone-Typ“ jedes
weitere rclone-Backend.

```
make plugin-cloud-sync   # baut build/simplenas-plugin-cloud-sync_<version>_linux-arm64.tar.gz (+ .sha256)
sudo simplenas plugin install build/simplenas-plugin-cloud-sync_*.tar.gz --sha256 <hex>
sudo simplenas plugin enable cloud-sync
```

Beim ersten Aktivieren installiert der Install-Hook das Ubuntu-Paket `rclone`
über die Kern-API (es wird in `/etc/simplenas/installed-packages` vermerkt und
bei `plugin uninstall --purge` wieder entfernt). Danach erscheint der Eintrag
**Cloud-Sync** in der Navigation (nur für Administratoren).

## Begriffe

* **Remote**: eine Verbindung zu einem Speicher (Zugangsdaten, Endpunkt).
  Remotes stehen in `/etc/simplenas/plugins/cloud-sync/rclone.conf` (0600);
  Passwörter werden wie bei `rclone obscure` verschleiert, OAuth-Tokens
  aktualisiert rclone dort selbst.
* **Auftrag**: ein lokaler Ordner und ein `remote:pfad` mit Richtung und Modus.
  Aufträge stehen in `/var/lib/simplenas/plugins/cloud-sync/data/tasks.json`,
  die Lauf-Historie je Auftrag unter `data/runs/` (Anzahl einstellbar).

## Richtung und Modus

| Richtung | Bedeutung | Modus |
|----------|-----------|-------|
| NAS → Cloud (`push`) | lokaler Ordner ist die Quelle | **Spiegeln** (`rclone sync`: löscht im Ziel, was in der Quelle fehlt) oder **Kopieren** (`rclone copy`: löscht nie) |
| Cloud → NAS (`pull`) | Remote ist die Quelle | wie oben |
| Beidseitig (`bisync`) | beide Seiten ändern sich | `rclone bisync`; der erste Lauf ist automatisch ein `--resync`, nach einem Abbruch ebenfalls |

Sicherheitsstopp beim Spiegeln: ist die **Quelle leer** (lokaler Ordner ohne
Einträge, oder Remote-Pfad leer/fehlend), bricht der Lauf ab, statt das Ziel
zu leeren. Der Lauf lässt sich dann bewusst erzwingen („Erzwingen“), oder man
wählt „Kopieren“. Liegt der lokale Ordner auf einem Datenträger, den der Kern
als nicht eingehängt meldet, startet der Lauf gar nicht. Ein **Probelauf**
(`--dry-run`) zeigt, was passieren würde.

Lokale Ordner müssen unter einer Freigabe, einem eingebundenen Datenträger
oder unter `/srv`, `/home`, `/media`, `/mnt`, `/data`, `/export` liegen und
existieren (anlegen über die Seite *Dateien*). Dateien, die rclone beim Holen
anlegt, gehören root; die Rechte für Benutzer kommen über die Standard-ACL
der Freigabe.

Ausschlüsse (eine Zeile je Muster, rclone-Filtersyntax; `.recycle/**`,
`.DS_Store`, `Thumbs.db` sind vorbelegt), Bandbreitenlimit je Auftrag oder
global (`--bwlimit`, auch als Zeitplan `08:00,512k 19:00,10M 23:00,off`),
parallele Übertragungen/Prüfungen und die Protokollstufe sind einstellbar.

## Zeitpläne

Ein Auftrag mit Cron-Ausdruck legt sich seinen Zeitplan im Kern selbst an
(Art `plugin.cloud-sync.task`, Parameter `task` = Name des Auftrags, Name
„Cloud-Sync: …“, Zeitlimit 12 h oder der eingestellte Wert). Er erscheint auf
der Seite *Zeitpläne* und lässt sich dort auch starten; der Lauf wird in beiden
Historien protokolliert. Ändert man Auftrag oder Cron, ersetzt das Plugin den
Zeitplan; ohne Cron-Ausdruck läuft der Auftrag nur manuell. Beim Start des
Plugins werden Zeitpläne und Aufträge abgeglichen.

## OAuth-Dienste (Google Drive, OneDrive, Dropbox, pCloud, Box, Yandex)

Der Pi hat keinen Browser, deshalb wird das Token auf einem anderen Rechner
geholt: rclone von rclone.org installieren und

```
rclone authorize "drive"          # bzw. onedrive, dropbox, pcloud, box, yandex
```

ausführen, im Browser anmelden und das ausgegebene JSON (`{"access_token": …}`)
in das Feld *OAuth-Token* einfügen. OneDrive braucht zusätzlich die
Laufwerks-ID; „Laufwerke ermitteln“ fragt sie mit dem Token bei Microsoft
Graph ab. Wer eine eigene OAuth-App nutzt, trägt Client-ID/Secret ein und ruft
`rclone authorize "drive" "CLIENT_ID" "CLIENT_SECRET"` auf.

Nicht abgedeckt: iCloud Drive (braucht die interaktive 2FA-Einrichtung von
rclone; mit einem fertigen Trust-Token über „Eigener rclone-Typ“ nutzbar).

## API

`/api/v1/plugins/cloud-sync/api/…` (Administratoren, Sitzungscookie):
`GET status`, `GET remote-types`, `GET|POST remotes`, `PUT|DELETE remotes/{name}`,
`POST remotes/{name}/test`, `POST obscure`, `POST onedrive/drives`, `GET locations`,
`GET|POST tasks`, `PUT|DELETE tasks/{id}`, `POST tasks/{id}/run {dry_run,resync,force}`,
`POST tasks/{id}/cancel`, `GET tasks/{id}/runs[/{run}]`. Fehler kommen als
`{"error","code","field"}` (`invalid_field`, `not_found`, `running`, `in_use`).

## Tests

`go test ./plugins/cloud-sync/` prüft Manifest, rclone.conf-Format,
Verschleierung, Validierung, Zeitplan-Abgleich gegen einen Fake-Kern und die
Läufe gegen ein Fake-rclone (JSON-Log, Sicherheitsstopps, Abbruch, Bisync).
