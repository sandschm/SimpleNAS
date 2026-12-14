# Beispiel-Plugin

Referenz für das SimpleNAS-Plugin-Protokoll, geschrieben mit dem Go-SDK
(`pkg/pluginsdk`). Es zeigt Einstellungen (inklusive maskiertem Geheimnis),
einen planbaren Job, eine Freigabe-Option mit smb.conf-Fragment, Events,
eine eigene API und eine eigene Seite im iframe.

```
make plugin-example      # baut build/simplenas-plugin-example_<version>_linux-arm64.tar.gz (+ .sha256)
simplenas plugin install build/simplenas-plugin-example_*.tar.gz
```

`plugin.json` wird beim Paketieren aus dem Manifest erzeugt, das das Binary
mit `simplenas-plugin-example manifest` ausgibt, damit Paket und Programm
nie auseinanderlaufen. Die Anleitung steht in [docs/plugins.md](../../docs/plugins.md).
