# ClamAV-Plugin

Virenschutz für das NAS mit [ClamAV](https://www.clamav.net): Zugriffsschutz
je Freigabe, geplante und manuelle Scans, automatische Signatur-Updates und
eine Quarantäne mit Wiederherstellen.

```
make plugin-clamav       # baut build/simplenas-plugin-clamav_<version>_linux-arm64.tar.gz (+ .sha256)
sudo simplenas plugin install build/simplenas-plugin-clamav_*.tar.gz --sha256 <hex>
sudo simplenas plugin enable clamav
```

Voraussetzung sind 3 GB RAM: clamd hält die Signaturen im Speicher (rund 1 GB).

Die Übersicht von SimpleNAS zeigt eine Kachel *Virenscanner* mit denselben
fünf Werten wie der Kopf der Plugin-Seite: Scanner, Signaturen (Stand und
Alter), Freigaben mit Zugriffsschutz, Funde in 24 Stunden und Dateien in der
Quarantäne (ab Version 0.2.0, braucht einen Kern mit Übersichtskacheln).

## Was die Einrichtung tut

Der Install-Hook läuft beim ersten Aktivieren und nach jedem Plugin-Update;
beim ersten Mal dauert er ein bis zwei Minuten (Pakete, rund 110 MB Signaturen).

* installiert `clamav-daemon` und `clamav-freshclam` über die Kern-API (sie
  stehen damit in `/etc/simplenas/installed-packages` und verschwinden bei
  `plugin uninstall --purge` wieder),
* schaltet die Units der Distribution ab (`clamav-daemon.service`/`.socket`,
  `clamav-freshclam.service`, `clamav-freshclam-once.timer`,
  `clamav-clamonacc.service`): das Plugin betreibt einen eigenen clamd und
  plant freshclam selbst,
* schreibt `/etc/clamav/simplenas-clamd.conf` und die Unit
  `simplenas-clamd.service`: clamd läuft als Benutzer `clamav` mit genau
  einer Capability (`CAP_DAC_READ_SEARCH`, alle Dateien lesen) auf einem
  schreibgeschützten Systemabbild. Ein Fehler im Scanner kann so keine
  Dateien verändern,
* ergänzt das AppArmor-Profil von clamd in
  `/etc/apparmor.d/local/usr.sbin.clamd` um einen markierten Block: die
  Capability, die eigene Konfiguration und Lesezugriff auf `/srv`, `/home`,
  `/media`, `/mnt`, `/data`, `/export` sowie alle Freigaben und Datenträger
  (wird bei Änderungen an Freigaben und Datenträgern nachgeführt),
* lädt die Signaturen mit `freshclam` und legt zwei Zeitpläne an:
  *ClamAV: Virensignaturen aktualisieren* (alle drei Stunden) und
  *ClamAV: alle Freigaben prüfen* (sonntags 02:30). Beide lassen sich auf der
  Seite *Zeitpläne* ändern oder löschen; sie werden nicht erneut angelegt.

## Zugriffsschutz

Je Freigabe im Freigabe-Editor (Abschnitt *ClamAV*): *Beim Zugriff auf Viren
prüfen* und was mit einer infizierten Datei geschieht (in Quarantäne
verschieben, löschen, nur sperren). Eine infizierte Datei lässt sich nicht
öffnen (`ACCESS_DENIED`); wenige Sekunden später führt das Plugin die Aktion
aus. Es erfährt von dem Fund aus clamds Protokoll, deshalb sieht die
Fundliste auch gesperrte Zugriffe.

Zwei Techniken, Einstellung *Technik des Zugriffsschutzes* (Standard
*Automatisch*):

| Technik | Wirkt auf | Wird gewählt, wenn |
|---------|-----------|--------------------|
| Samba-Modul `vfs_virusfilter` | Zugriffe über SMB | Samba älter als 4.23 und das Modul installiert ist |
| Kernel-Überwachung (fanotify, `clamonacc`) | jeden Zugriff eines Benutzers (SMB, NFS-Benutzer, SSH, Dateimanager unter Benutzerrechten) | sonst |

**Warum zwei.** Samba 4.23 und 4.24 können wegen eines Fehlers
([Samba-Bug 15969](https://bugzilla.samba.org/show_bug.cgi?id=15969)) keinen
Scanner erreichen: der Unix-Socket wird mit dem TCP-Protokoll geöffnet, der
Verbindungsaufbau scheitert, und Dateien gehen ungeprüft durch. Das Plugin
schreibt deshalb auf diesen Versionen keine `virusfilter`-Zeilen in die
Freigabe. Wer das Modul dort erzwingt, bekommt eine Fehlermeldung in Health
und auf der Seite statt eines stillen Lochs. Sobald eine korrigierte
Samba-Version bekannt ist, wird die Grenze im Plugin angehoben.

**Kernel-Überwachung im Detail.** `simplenas-clamonacc.service` läuft, solange
mindestens eine Freigabe geschützt ist. Prozesse von `root` und clamd selbst
werden nicht aufgehalten (`OnAccessExcludeRootUID`, `OnAccessExcludeUname`):
Backups, Cloud-Sync und das Verschieben in die Quarantäne bleiben schnell und
können sich nicht selbst blockieren; alles, was unter einem Benutzerkonto
läuft, wartet beim Öffnen auf das Ergebnis. Ein Upload wird beim ersten Öffnen
geprüft, spätestens beim nächsten geplanten Scan.

`clamonacc` 1.5 markiert auf dem Testsystem nur die Ordner, die man ihm nennt,
nicht deren vorhandene Unterordner. Das Plugin übergibt deshalb die
vollständige Ordnerliste aller geschützten Freigaben
(`/etc/clamav/simplenas-onaccess.list`). Neu angelegte Ordner markiert
`clamonacc` selbst. Für Ordnerbäume, die von außerhalb hineinverschoben
werden, vergleicht das Plugin zwei Minuten nach dem Start und danach alle zehn
Minuten die Markierungen (`/proc/<pid>/fdinfo`) mit den vorhandenen Ordnern
und baut die Liste bei Lücken neu auf (kurzer Neustart von `clamonacc`). Hilft
das dreimal nicht, meldet Health die Zahl der unüberwachten Ordner. Reicht das
inotify-Limit des Kernels für die Zahl der Ordner nicht, hebt das Plugin
`fs.inotify.max_user_watches` über `/etc/sysctl.d/60-simplenas-clamav.conf` an.

## Scans

Der Job *Virenscan* (Zeitplan oder *Jetzt prüfen* auf der Plugin-Seite) prüft
alle aktivierten Freigaben, eine Freigabe oder einen Ordner (absoluter Pfad
unter einer Freigabe, einem Datenträger oder `/srv`, `/home`, `/media`,
`/mnt`, z. B. `/srv/homes`). clamd prüft mit allen Threads (`MULTISCAN`) und
liest dank der Capability auch Dateien, die nur ihr Besitzer lesen darf.
Funde werden je nach Einstellung in Quarantäne verschoben oder nur gemeldet.
Nicht eingehängte Datenträger und fehlende Ordner werden übersprungen.

## Quarantäne

Eine Datei kommt per Umbenennen in die Quarantäne, das kostet weder Zeit noch
Platz, geht aber nicht über Dateisystemgrenzen. Dateien auf dem Dateisystem
des Plugins landen unter
`/var/lib/simplenas/plugins/clamav/data/quarantine`, Dateien auf anderen
Datenträgern unter `<Einhängepunkt>/.simplenas-quarantine` (Verzeichnis 0700
root; von Scans und vom Zugriffsschutz ausgenommen). Jeder Eintrag merkt sich
Ursprungspfad, Signatur, Besitzer, Rechte und Änderungszeit; *Wiederherstellen*
legt die Datei genau so zurück (nicht, wenn dort inzwischen eine Datei gleichen
Namens liegt). Eine wiederhergestellte infizierte Datei wird beim nächsten
Zugriff wieder gesperrt; für Fehlalarme gibt es die Ausnahmen in den
Einstellungen.

## Signaturen

Der Job *Virensignaturen aktualisieren* ruft `freshclam` mit der Konfiguration
der Distribution auf und lässt clamd neu laden (`systemctl reload`). Health
warnt, wenn die Signaturen älter sind als eingestellt (Standard drei Tage).
Ohne Netz bei der Installation fehlen die Signaturen zunächst; der erste
erfolgreiche Update-Lauf startet clamd.

## Sicherheit und Grenzen

* Der clamd-Socket (`/run/clamav/clamd.ctl`) ist wie bei der Distribution für
  alle lokalen Benutzer offen, weil Samba ihn im Namen des angemeldeten
  Benutzers anspricht. Ab ClamAV 1.5 schaltet das Plugin deshalb die
  Protokoll-Kommandos `SHUTDOWN`, `RELOAD` und `STATS` ab. Ein lokaler Benutzer
  kann clamd weiterhin eine Datei prüfen lassen und erfährt so, ob sie
  existiert und infiziert ist, aber nicht ihren Inhalt.
* Dateien über der eingestellten Größe (Standard 100 MB, höchstens 2000 MB)
  werden nicht geprüft.
* Antwortet clamd nicht (Neustart, Signaturen werden geladen), bleiben Dateien
  standardmäßig erreichbar; *Zugriff sperren, wenn der Scanner nicht antwortet*
  dreht das um.
* Deaktivieren des Plugins nimmt den Zugriffsschutz aus den Freigaben
  (Samba-Modul), clamd und `clamonacc` laufen weiter. Erst das Deinstallieren
  stoppt sie und entfernt Konfiguration, AppArmor-Block und Units; mit
  `--purge` auch Quarantäne, Protokolle und die Pakete. Die Units der
  Distribution bleiben abgeschaltet.

## API

`/api/v1/plugins/clamav/api/…` (Administratoren, Sitzungscookie und
CSRF-Token): `GET status`, `GET detections`, `DELETE detections`,
`GET quarantine`, `POST quarantine/{id}/restore`, `DELETE quarantine/{id}`,
`DELETE quarantine`, `GET runs`, `GET runs/{id}`,
`POST scan {share_id|path}`, `POST scan/cancel`, `POST update`.

## Tests

`go test ./plugins/clamav/` prüft Manifest, Konfigurations- und Unit-Dateien,
AppArmor-Block, das clamd-Protokoll gegen einen Fake-clamd, Quarantäne,
Fundliste und Log-Auswertung, beide Techniken des Zugriffsschutzes (Auswahl,
Ordnerliste, Kontrolle der Markierungen), Scans, Updates, Install- und
Uninstall-Hook gegen einen Fake-Kern sowie die API. Die Ergebnisse auf
echter Hardware stehen in [docs/testing.md](../../docs/testing.md).
