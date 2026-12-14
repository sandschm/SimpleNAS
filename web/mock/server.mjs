// Minimal mock of the SimpleNAS API for frontend development without a Pi.
// Usage: node mock/server.mjs  (serves ../dist + /api/v1 on :8080)
//        VITE_API_TARGET=http://localhost:8080 npm run dev   (hot reload)
// Env:   MOCK_UPGRADE=1      the available release is a breaking upgrade
//        MOCK_MAINTENANCE=1  public/info reports maintenance: upgrade_required
//        MOCK_NO_CATALOG=1   no plugin catalog configured
import http from 'node:http'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const dist = path.join(path.dirname(fileURLToPath(import.meta.url)), '..', 'dist')
const admin = { username: 'admin', display_name: 'Local administrator', role: 'admin', groups: [], uid: 0, gid: 0, local: true }
const alice = { username: 'alice', display_name: 'Alice Example', role: 'user', groups: ['nas-users', 'family'], uid: 10000, gid: 10000, home: '/srv/homes/alice', local: false }
let session = null
const now = () => new Date().toISOString()

const users = [
  { username: 'alice', uid: 10000, gid: 10000, display_name: 'Alice Example', email: 'alice@example.org', home: '/srv/homes/alice', shell: '/bin/bash', groups: ['family', 'nas-admins', 'nas-users'], admin: true, sudo: true, docker: false, local_login: true, disabled: false, password_set: 1733000000 },
  { username: 'bob', uid: 10001, gid: 10000, display_name: 'Bob Builder', email: '', home: '/srv/homes/bob', shell: '/usr/sbin/nologin', groups: ['nas-users'], admin: false, sudo: false, docker: true, local_login: false, disabled: false, password_set: 1733000000 },
  { username: 'carol', uid: 10002, gid: 10000, display_name: 'Carol', email: '', home: '/srv/homes/carol', shell: '/usr/sbin/nologin', groups: ['nas-users', 'family'], admin: false, sudo: false, docker: false, local_login: false, disabled: true, password_set: 0 },
]
const groups = [
  { name: 'nas-users', gid: 10000, description: 'All SimpleNAS users', members: ['alice', 'bob', 'carol'], builtin: true },
  { name: 'nas-admins', gid: 10001, description: 'Web UI administrators', members: ['alice'], builtin: true },
  { name: 'nas-sudo', gid: 10002, description: 'sudo', members: ['alice'], builtin: true },
  { name: 'nas-docker', gid: 10003, description: 'docker', members: ['bob'], builtin: true },
  { name: 'family', gid: 10100, description: 'Family members', members: ['alice', 'carol'], builtin: false },
]
const connect = (n, nfs) => ({ smb_url: `smb://192.168.1.50/${n}`, unc_path: `\\\\192.168.1.50\\${n}`, nfs_path: nfs ? `192.168.1.50:/media/simplenas/data/${n}` : '', hostnames: ['nas.local', '192.168.1.50'] })
const shares = [
  { id: 'a1', name: 'Media', path: '/media/simplenas/data/media', comment: 'Movies and music', enabled: true, browseable: true, guest_ok: false, guest_access: 'ro', acl: [{ subject: 'group:family', access: 'rw' }, { subject: 'user:bob', access: 'ro' }], smb: true, nfs: true, nfs_clients: [{ host: '192.168.1.0/24', access: 'rw' }], time_machine: false, time_machine_max_gb: 0, recycle_bin: true, mount_id: 'm1', fstype: 'ext4', posix_acl: true, exists: true, total: 2e12, used: 1.2e12, connect: connect('Media', true),
    plugins: { clamav: { on_access: true, max_file_mb: 200, infected_action: 'quarantine' }, 'old-plugin': { keep_me: 1 } } },
  { id: 'a2', name: 'TimeMachine', path: '/media/simplenas/data/tm', comment: '', enabled: true, browseable: true, guest_ok: false, guest_access: 'ro', acl: [{ subject: 'user:alice', access: 'rw' }], smb: true, nfs: false, nfs_clients: [], time_machine: true, time_machine_max_gb: 500, recycle_bin: false, mount_id: 'm1', fstype: 'ext4', posix_acl: true, exists: true, total: 2e12, used: 1.2e12, connect: connect('TimeMachine'), plugins: {} },
  { id: 'a3', name: 'Stick', path: '/media/simplenas/stick', comment: 'USB stick', enabled: true, browseable: true, guest_ok: true, guest_access: 'rw', acl: [], smb: true, nfs: false, nfs_clients: [], time_machine: false, time_machine_max_gb: 0, recycle_bin: false, mount_id: 'm2', fstype: 'vfat', posix_acl: false, exists: true, total: 64e9, used: 10e9, connect: connect('Stick'), plugins: {} },
]
const mounts = [
  { id: 'm1', name: 'data', kind: 'disk', source: 'UUID=dead-beef', fstype: 'ext4', options: 'noatime,acl', mountpoint: '/media/simplenas/data', automount: false, mounted: true, total: 2e12, used: 1.2e12, device: '/dev/sda1', present: true, posix_acl: true },
  { id: 'm2', name: 'stick', kind: 'disk', source: 'UUID=1234-ABCD', fstype: 'vfat', options: '', mountpoint: '/media/simplenas/stick', automount: false, mounted: true, total: 64e9, used: 10e9, device: '/dev/sdb1', present: true, posix_acl: false },
  { id: 'm3', name: 'synology-backup', kind: 'cifs', source: '//192.168.1.20/backup', fstype: 'cifs', options: '', mountpoint: '/media/simplenas/synology-backup', automount: true, mounted: false, total: 0, used: 0, present: true, username: 'backup', posix_acl: false },
]
const devices = [
  { name: 'mmcblk0', path: '/dev/mmcblk0', type: 'disk', size: 64e9, fstype: '', label: '', uuid: '', model: '', vendor: '', serial: '0x1234', tran: 'mmc', removable: false, hotplug: false, ro: false, mountpoints: [], usb: false, system: true, in_use: true, raid_member: false, zfs_member: false, children: [
    { name: 'mmcblk0p1', path: '/dev/mmcblk0p1', type: 'part', size: 5e8, fstype: 'vfat', label: 'system-boot', uuid: 'x', mountpoints: ['/boot/firmware'], system: true, in_use: true, children: [] },
    { name: 'mmcblk0p2', path: '/dev/mmcblk0p2', type: 'part', size: 63e9, fstype: 'ext4', label: 'writable', uuid: 'y', mountpoints: ['/'], system: true, in_use: true, children: [] }] },
  { name: 'sda', path: '/dev/sda', type: 'disk', size: 2e12, fstype: '', label: '', uuid: '', model: 'Elements 25A3', vendor: 'WD', serial: 'WX1', tran: 'usb', removable: false, hotplug: true, ro: false, mountpoints: [], usb: true, system: false, in_use: true, raid_member: false, zfs_member: false, children: [
    { name: 'sda1', path: '/dev/sda1', type: 'part', size: 2e12, fstype: 'ext4', label: 'data', uuid: 'dead-beef', mountpoints: ['/media/simplenas/data'], usb: true, system: false, in_use: true, children: [], managed: 'm1' }] },
  { name: 'sdb', path: '/dev/sdb', type: 'disk', size: 64e9, fstype: '', label: '', uuid: '', model: 'DataTraveler', vendor: 'Kingston', serial: 'K1', tran: 'usb', removable: true, hotplug: true, ro: false, mountpoints: [], usb: true, system: false, in_use: true, raid_member: false, zfs_member: false, children: [
    { name: 'sdb1', path: '/dev/sdb1', type: 'part', size: 64e9, fstype: 'vfat', label: 'STICK', uuid: '1234-ABCD', mountpoints: ['/media/simplenas/stick'], usb: true, system: false, in_use: true, children: [], managed: 'm2' }] },
  { name: 'sdc', path: '/dev/sdc', type: 'disk', size: 4e12, fstype: '', label: '', uuid: '', model: 'My Passport', vendor: 'WD', serial: 'P1', tran: 'usb', removable: false, hotplug: true, ro: false, mountpoints: [], usb: true, system: false, in_use: false, raid_member: false, zfs_member: false, children: [
    { name: 'sdc1', path: '/dev/sdc1', type: 'part', size: 4e12, fstype: 'ntfs', label: 'Passport', uuid: 'NTFS1', mountpoints: [], usb: true, system: false, in_use: false, children: [] }] },
  { name: 'sdd', path: '/dev/sdd', type: 'disk', size: 4e12, fstype: '', label: '', uuid: '', model: 'My Passport', vendor: 'WD', serial: 'P2', tran: 'usb', removable: false, hotplug: true, ro: false, mountpoints: [], usb: true, system: false, in_use: false, raid_member: false, zfs_member: false, children: [] },
]
const arrays = [{ name: 'md127', path: '/dev/md127', label: 'backup', level: 'raid1', size: 4e12, state: 'clean, resyncing', degraded: false, devices: [{ path: '/dev/sde', state: 'active sync' }, { path: '/dev/sdf', state: 'active sync' }], uuid: 'u', fstype: '', fs_uuid: '', mountpoint: '', sync: { action: 'resync', percent: 42.5, finish: '95.2min', speed: '120000K/sec' } }]
const containers = [
  { id: 'abc123def456', name: 'jellyfin', image: 'jellyfin/jellyfin:latest', state: 'running', status: 'Up 3 days', created: 1733000000, ports: ['8096->8096/tcp'], project: 'media', service: 'jellyfin' },
  { id: 'bcd234efa567', name: 'media-db-1', image: 'postgres:16', state: 'exited', status: 'Exited (0) 2 hours ago', created: 1733000000, ports: ['5432/tcp'], project: 'media', service: 'db' },
  { id: 'cde345fab678', name: 'portainer', image: 'portainer/portainer-ce', state: 'running', status: 'Up 5 days', created: 1733000000, ports: ['9443->9443/tcp'] },
]
const projects = [
  { name: 'media', containers: containers.slice(0, 2), running: 1, config_files: ['/srv/compose/media/compose.yaml'], working_dir: '/srv/compose/media', updatable: true, managed: true },
  { name: '', containers: [containers[2]], running: 1, config_files: [], updatable: false, managed: false },
]
// compose files of the projects deployed from the UI
const composeFiles = { media: { compose: 'services:\n  jellyfin:\n    image: jellyfin/jellyfin:latest\n    ports:\n      - "8096:8096"\n  db:\n    image: postgres:16\n', env: 'TZ=Europe/Berlin\n' } }
const sha = (c) => 'sha256:' + c.repeat(64)
let dockerImages = [
  { id: sha('a'), short_id: 'a'.repeat(12), tags: ['jellyfin/jellyfin:latest'], repos: [], size: 1.1e9, created: 1733000000, in_use: true, containers: ['jellyfin'] },
  { id: sha('b'), short_id: 'b'.repeat(12), tags: ['postgres:16'], repos: [], size: 4.3e8, created: 1731000000, in_use: true, containers: ['media-db-1'] },
  { id: sha('c'), short_id: 'c'.repeat(12), tags: ['portainer/portainer-ce:latest'], repos: [], size: 2.9e8, created: 1730000000, in_use: true, containers: ['portainer'] },
  { id: sha('d'), short_id: 'd'.repeat(12), tags: ['nginx:1.27', 'nginx:latest'], repos: [], size: 1.9e8, created: 1729000000, in_use: false, containers: [] },
  { id: sha('e'), short_id: 'e'.repeat(12), tags: [], repos: ['jellyfin/jellyfin'], size: 1.05e9, created: 1725000000, in_use: false, containers: [] },
  { id: sha('f'), short_id: 'f'.repeat(12), tags: [], repos: [], size: 6.1e7, created: 1720000000, in_use: false, containers: [] },
]
const imagesAnswer = () => {
  const list = [...dockerImages].sort((a, b) => Number(a.in_use) - Number(b.in_use))
  const unused = list.filter((i) => !i.in_use)
  return { available: true, images: list, total_size: list.reduce((n, i) => n + i.size, 0), unused: { count: unused.length, size: unused.reduce((n, i) => n + i.size, 0) } }
}
const projectOrFail = (name) => { const pr = projects.find((x) => x.name && x.name === name && x.managed); if (!pr) throw [400, { error: `compose project was not deployed from SimpleNAS: "${name}"`, code: 'not_managed' }]; return pr }
function deployMock(name, b, create) {
  const dir = `/srv/compose/${name}`
  if (!/^[a-z0-9][a-z0-9_-]{0,62}$/.test(name || '')) throw [400, { error: `invalid project name: "${name}"`, code: 'invalid_name' }]
  if (!String(b.compose || '').trim()) throw [400, { error: 'invalid compose file: the file is empty', code: 'invalid_compose' }]
  if (create && projects.find((x) => x.name === name)) throw [409, { error: `compose project already exists: "${name}"`, code: 'exists' }]
  const check = `$ docker compose -p ${name} -f ${dir}/.compose.yaml.new --project-directory ${dir} --env-file ${dir}/.env.new config --quiet`
  if (!/^services:/m.test(b.compose)) throw [400, { error: 'docker compose rejected the file', code: 'invalid_compose', log: [check, 'validating compose.yaml: (root) Additional property servces is not allowed', 'error: exit status 15'].join('\n') }]
  composeFiles[name] = { compose: b.compose, env: b.env || '' }
  let pr = projects.find((x) => x.name === name)
  if (!pr) { pr = { name, containers: [], running: 0, config_files: [`${dir}/compose.yaml`], working_dir: dir, updatable: true, managed: true }; projects.unshift(pr) }
  if (!pr.containers.length) { pr.containers = [{ id: Math.random().toString(16).slice(2, 14), name: `${name}-app-1`, image: 'nginx:latest', state: 'running', status: 'Up 2 seconds', created: Date.now() / 1000, ports: ['8080->80/tcp'], project: name, service: 'app' }]; pr.running = 1; pr.updatable = true }
  return { ok: true, name, log: [check, `$ docker compose -p ${name} -f ${dir}/compose.yaml --project-directory ${dir} up -d --remove-orphans`, ` Network ${name}_default Created`, ` Container ${name}-app-1 Started`].join('\n') }
}

// ---------------------------------------------------------------------------------------------- plugins
const L = (de, en) => ({ de, en })
const SECRET = '••••••'
const pluginSchemas = {
  clamav: [
    { key: 'quarantine_dir', type: 'path', label: L('Quarantäne-Verzeichnis', 'Quarantine directory'), help: L('Infizierte Dateien werden hierhin verschoben.', 'Infected files are moved here.'), required: true, default: '/srv/quarantine' },
    { key: 'update_interval_h', type: 'int', label: L('Signatur-Update (Stunden)', 'Signature update (hours)'), min: 1, max: 168, default: 6, required: true },
    { key: 'notify', type: 'bool', label: L('Bei Fund benachrichtigen', 'Notify on detection'), help: L('Schreibt einen Eintrag ins Systemprotokoll.', 'Writes an entry to the system log.'), default: true },
    { key: 'action', type: 'select', label: L('Aktion bei Fund', 'Action on detection'), required: true, default: 'quarantine', options: [
      { value: 'quarantine', label: L('In Quarantäne verschieben', 'Move to quarantine') }, { value: 'delete', label: L('Löschen', 'Delete') }, { value: 'log', label: L('Nur protokollieren', 'Log only') }] },
    { key: 'api_token', type: 'password', label: L('API-Token (Threat-Intel)', 'API token (threat intel)'), help: L('Optional.', 'Optional.'), secret: true },
    { key: 'exclude', type: 'text', label: L('Ausschlüsse (ein Muster je Zeile)', 'Exclusions (one pattern per line)') },
  ],
  rclone: [
    { key: 'remote', type: 'string', label: L('Remote-Name', 'Remote name'), required: true, default: 'gdrive' },
    { key: 'token', type: 'password', label: L('OAuth-Token', 'OAuth token'), secret: true, required: true },
    { key: 'bandwidth_mbit', type: 'int', label: L('Bandbreite (MBit/s, 0 = unbegrenzt)', 'Bandwidth (Mbit/s, 0 = unlimited)'), min: 0, max: 10000, default: 0 },
    { key: 'target_mount', type: 'mount', label: L('Ziel-Laufwerk für Downloads', 'Target mount for downloads') },
    { key: 'default_share', type: 'share', label: L('Standard-Freigabe', 'Default share') },
  ],
  uploaded: [{ key: 'greeting', type: 'string', label: L('Begrüßung', 'Greeting'), default: 'Hallo' }],
}
const pluginSettings = {
  clamav: { quarantine_dir: '/srv/quarantine', update_interval_h: 6, notify: true, action: 'quarantine', api_token: 'real-secret-token', exclude: '*.iso\n*.tmp' },
  rclone: { remote: 'gdrive', token: 'ya29.secret', bandwidth_mbit: 0, target_mount: 'm1', default_share: 'a1' },
}
const clamavShareOptions = [
  { key: 'on_access', type: 'bool', label: L('Beim Zugriff scannen', 'Scan on access'), help: L('Blockiert infizierte Dateien beim Öffnen (vfs_virusfilter).', 'Blocks infected files on open (vfs_virusfilter).'), default: false },
  { key: 'max_file_mb', type: 'int', label: L('Max. Dateigröße (MB)', 'Max. file size (MB)'), min: 1, max: 4096, default: 100 },
  { key: 'infected_action', type: 'select', label: L('Bei Fund', 'On detection'), default: 'quarantine', options: [{ value: 'quarantine', label: L('Quarantäne', 'Quarantine') }, { value: 'delete', label: L('Löschen', 'Delete') }, { value: 'nothing', label: L('Nur melden', 'Report only') }] },
]
const pluginList = [
  { id: 'clamav', name: 'ClamAV', version: '0.1.0', description: L('Virenscanner für Freigaben (vfs_virusfilter) mit geplanten Scans.', 'Antivirus for shares (vfs_virusfilter) with scheduled scans.'), homepage: 'https://github.com/simplenas/plugin-clamav',
    enabled: true, state: 'running', error: null, health: { status: 'ok', message: 'clamd läuft, Signaturen vom 14.12.2026', details: { signatures: 8912344 } },
    nav: { label: L('Virenscanner', 'Antivirus'), icon: 'shield-check' }, ui: { mode: 'generic', entry: '', users: false }, has_settings: true, settings: pluginSchemas.clamav, share_options: clamavShareOptions,
    jobs: [
      { kind: 'scan', label: L('Freigabe scannen', 'Scan share'), params: [{ key: 'share_id', type: 'share', label: L('Freigabe', 'Share'), required: true }, { key: 'deep', type: 'bool', label: L('Archive entpacken', 'Unpack archives'), default: false }] },
      { kind: 'freshclam', label: L('Signaturen aktualisieren', 'Update signatures'), params: [] },
    ],
    requirements: { ok: true, problems: [] }, update_available: '0.2.0', installed_at: '2026-12-01T10:00:00Z' },
  { id: 'rclone', name: 'Cloud Sync', version: '1.2.0', description: L('Synchronisiert Freigaben mit Cloud-Speichern über rclone.', 'Synchronises shares with cloud storage via rclone.'), homepage: 'https://github.com/simplenas/plugin-rclone',
    enabled: true, state: 'running', error: null, health: { status: 'degraded', message: 'Letzte Synchronisation vor 3 Tagen fehlgeschlagen (Quota)', details: {} },
    nav: { label: L('Cloud-Sync', 'Cloud sync'), icon: 'cloud-upload' }, ui: { mode: 'iframe', entry: 'ui/index.html', users: true }, has_settings: true, settings: pluginSchemas.rclone, share_options: [],
    jobs: [{ kind: 'sync', label: L('Synchronisieren', 'Synchronise'), params: [{ key: 'share_id', type: 'share', label: L('Freigabe', 'Share'), required: true }, { key: 'direction', type: 'select', label: L('Richtung', 'Direction'), options: [{ value: 'up', label: L('Hochladen', 'Upload') }, { value: 'down', label: L('Herunterladen', 'Download') }] }] }],
    requirements: { ok: true, problems: [] }, update_available: null, installed_at: '2026-11-20T08:30:00Z' },
  { id: 'example', name: 'Example', version: '0.1.0', description: L('Beispiel-Plugin aus dem Repository (Vorlage).', 'Example plugin from the repository (template).'), homepage: '',
    enabled: true, state: 'error', error: 'Handshake fehlgeschlagen: GET /v1/manifest antwortete nicht innerhalb von 10 s (5 Abstürze in 10 min)', health: { status: 'error', message: 'Prozess beendet (Exit 1)', details: {} },
    nav: { label: L('Beispiel', 'Example'), icon: 'puzzle' }, ui: { mode: 'none', entry: '', users: false }, has_settings: false, settings: [], share_options: [], jobs: [],
    requirements: { ok: false, problems: ['Benötigt mindestens 3072 MB RAM (vorhanden: 2048 MB)'] }, update_available: null, installed_at: '2026-12-10T17:45:00Z' },
]
const catalogSrc = [
  { id: 'clamav', name: 'ClamAV', version: '0.2.0', description: L('Virenscanner für Freigaben (vfs_virusfilter).', 'Antivirus for shares (vfs_virusfilter).'), homepage: 'https://github.com/simplenas/plugin-clamav', installable: true, problems: [] },
  { id: 'rclone', name: 'Cloud Sync', version: '1.2.0', description: L('Synchronisiert Freigaben mit Cloud-Speichern.', 'Synchronises shares with cloud storage.'), homepage: 'https://github.com/simplenas/plugin-rclone', installable: true, problems: [] },
  { id: 'syncthing', name: 'Syncthing', version: '0.3.1', description: L('Peer-to-Peer-Synchronisation zwischen Geräten.', 'Peer-to-peer synchronisation between devices.'), homepage: 'https://syncthing.net', installable: true, problems: [] },
  { id: 'zfs-tools', name: 'ZFS Tools', version: '0.1.0', description: L('Snapshots und Scrubs für ZFS-Pools.', 'Snapshots and scrubs for ZFS pools.'), homepage: '', installable: false, problems: ['Benötigt Kern >= 0.4.0', 'Architektur arm64 nicht unterstützt'] },
]
const pluginLogs = (id) => Array.from({ length: 40 }, (_, i) => `${new Date(Date.now() - (40 - i) * 60000).toISOString()} plugin.${id} ${i % 7 === 0 ? 'WARN' : 'INFO'} ${['health check ok', 'settings pushed', 'job scan finished (0 infected)', 'reloading signatures', 'share-config hook for "Media"'][i % 5]}`)
const tasks = {}
let taskSeq = 1
function findPlugin(id) { return pluginList.find((p) => p.id === id) }
function pluginOrFail(id) { const p = findPlugin(id); if (!p) throw [404, { error: 'plugin not found', code: 'not_found' }]; return p }
function maskSettings(id) {
  const schema = pluginSchemas[id] || []
  const out = { ...(pluginSettings[id] || {}) }
  for (const f of schema) if ((f.secret || f.type === 'password') && out[f.key]) out[f.key] = SECRET
  return out
}
function startTask(pluginId, { fail = '', version = '0.1.0', name = pluginId } = {}) {
  const id = `t${taskSeq++}`
  const phases = ['downloading', 'verifying', 'extracting', 'installing', 'done']
  tasks[id] = { id, phase: phases[0], message: 'Lade simplenas-plugin-' + pluginId + '.tar.gz', ok: null, plugin_id: pluginId }
  let i = 0
  const step = () => {
    i++
    const t = tasks[id]
    if (fail && phases[i] === fail) { t.phase = 'failed'; t.ok = false; t.message = 'Prüfsumme stimmt nicht (erwartet 3b1f…, erhalten 9c2a…)'; return }
    t.phase = phases[i]
    t.message = { verifying: 'SHA-256 wird geprüft', extracting: 'Entpacke nach /usr/lib/simplenas/plugins/' + pluginId + '.new', installing: 'Manifest geprüft, Anforderungen ok', done: 'Installiert' }[t.phase] || ''
    if (t.phase === 'done') {
      t.ok = true
      const existing = findPlugin(pluginId)
      if (existing) { existing.version = version; existing.update_available = null; existing.installed_at = now() }
      else pluginList.push({ id: pluginId, name, version, description: L('Frisch installiert.', 'Freshly installed.'), homepage: '', enabled: false, state: 'installed', error: null, health: { status: 'unknown', message: '', details: {} }, nav: { label: L(name, name), icon: 'package' }, ui: { mode: 'generic', entry: '', users: false }, has_settings: !!pluginSchemas[pluginId], settings: pluginSchemas[pluginId] || [], share_options: [], jobs: [], requirements: { ok: true, problems: [] }, update_available: null, installed_at: now() })
      return
    }
    setTimeout(step, 1200)
  }
  setTimeout(step, 1200)
  return { task: id }
}
function setState(p, state, delayed) {
  p.state = state
  if (delayed) setTimeout(() => { if (p.state === state) { p.state = delayed; if (delayed === 'running' && p.health) p.health.status = p.health.status === 'unknown' ? 'ok' : p.health.status } }, 2500)
}

// ---------------------------------------------------------------------------------------------- scheduler
const jobKinds = [
  { kind: 'core.backup', label: L('Sicherung erstellen', 'Create backup'), description: L('Sichert Konfiguration, Zustand und LDAP-Verzeichnis.', 'Archives configuration, state and the LDAP directory.'), params: [{ key: 'reason', type: 'string', label: L('Grund', 'Reason') }], source: 'core' },
  { kind: 'core.compose-update', label: L('Compose-Projekt aktualisieren', 'Update compose project'), description: L('Zieht neue Images für ein Docker-Compose-Projekt und erstellt dessen Container neu.', 'Pulls new images for a Docker Compose project and recreates its containers.'), params: [{ key: 'project', type: 'string', label: L('Compose-Projekt', 'Compose project'), required: true }, { key: 'prune', type: 'bool', label: L('Alte Images löschen', 'Prune old images'), default: false }], source: 'core' },
  { kind: 'core.prune-backups', label: L('Alte Sicherungen löschen', 'Prune backups'), params: [{ key: 'keep', type: 'int', label: L('Behalten', 'Keep'), default: 10, min: 1 }], source: 'core' },
  { kind: 'core.update-check', label: L('Nach Updates suchen', 'Check for updates'), params: [], source: 'core' },
  { kind: 'plugin.clamav.scan', label: L('Freigabe scannen', 'Scan share'), params: [{ key: 'share_id', type: 'share', label: L('Freigabe', 'Share'), required: true }, { key: 'deep', type: 'bool', label: L('Archive entpacken', 'Unpack archives'), default: false }], source: 'plugin:clamav' },
]
const scheduleList = [
  { id: 'a1b2c3d4', name: 'Update-Prüfung', kind: 'core.update-check', params: {}, cron: '0 4 * * *', enabled: true, timeout_minutes: 120, created: '2026-12-14T00:00:00Z', updated: '2026-12-14T00:00:00Z', last_run: { id: 'r1', started: '2026-12-14T04:00:00Z', finished: '2026-12-14T04:00:02Z', ok: false, message: 'repository sandschm/SimpleNAS not found' }, next_run: '2026-12-15T04:00:00Z', orphaned: false, running: false },
  { id: 'b2c3d4e5', name: 'Compose: media', kind: 'core.compose-update', params: { project: 'media', prune: true }, cron: '0 4 * * 0', enabled: true, timeout_minutes: 120, created: '2026-12-14T00:00:00Z', updated: '2026-12-14T00:00:00Z', last_run: { id: 'r2', started: '2026-12-14T04:00:00Z', finished: '2026-12-14T04:01:12Z', ok: true, message: 'media: 1 container(s) recreated' }, next_run: '2026-12-21T04:00:00Z', orphaned: false, running: false },
  { id: 'c3d4e5f6', name: 'Virenscan Media', kind: 'plugin.clamav.scan', params: { share_id: 'a1', deep: false }, cron: '0 2 * * *', enabled: false, timeout_minutes: 240, created: '2026-12-10T00:00:00Z', updated: '2026-12-12T00:00:00Z', last_run: null, next_run: null, orphaned: false, running: false },
  { id: 'd4e5f6a7', name: 'Alter Plugin-Job', kind: 'plugin.gone.job', params: {}, cron: '@weekly', enabled: true, timeout_minutes: 120, created: '2026-11-01T00:00:00Z', updated: '2026-11-01T00:00:00Z', last_run: null, next_run: null, orphaned: true, running: false },
]
const runHistory = {
  a1b2c3d4: [{ id: 'r1', schedule_id: 'a1b2c3d4', kind: 'core.update-check', trigger: 'cron', started: '2026-12-14T04:00:00Z', finished: '2026-12-14T04:00:02Z', ok: false, message: 'repository sandschm/SimpleNAS not found', log: ['GET https://api.github.com/repos/sandschm/SimpleNAS/releases/latest', '404 Not Found'] }],
  b2c3d4e5: [{ id: 'r2', schedule_id: 'b2c3d4e5', kind: 'core.compose-update', trigger: 'cron', started: '2026-12-14T04:00:00Z', finished: '2026-12-14T04:01:12Z', ok: true, message: 'media: 1 container(s) recreated', log: composeLog('media', true) }],
}
function composeLog(name, changed) {
  return [
    `$ docker compose -p ${name} -f /srv/compose/${name}/compose.yaml --project-directory /srv/compose/${name} pull --ignore-buildable`,
    ' jellyfin Pulling', ' jellyfin Pulled',
    `$ docker compose -p ${name} -f /srv/compose/${name}/compose.yaml --project-directory /srv/compose/${name} up -d --remove-orphans`,
    ...(changed ? [` Container ${name}-jellyfin-1 Recreated`, ` Container ${name}-jellyfin-1 Started`] : [` Container ${name}-jellyfin-1 Running`]),
  ]
}
const scheduleOrFail = (id) => { const s = scheduleList.find((x) => x.id === id); if (!s) throw [404, { error: 'schedule not found', code: 'not_found' }]; return s }
function applySpec(s, b) {
  if (!b.name || !String(b.name).trim()) throw [400, { error: 'invalid schedule: name is required', code: 'bad_request' }]
  if (!jobKinds.find((k) => k.kind === b.kind) && !(s.kind && s.kind === b.kind)) throw [400, { error: `unknown job kind: "${b.kind}"`, code: 'unknown_kind' }]
  if (!/^(@(hourly|daily|weekly|monthly|yearly)|\S+ \S+ \S+ \S+ \S+)$/.test(String(b.cron || '').trim())) throw [400, { error: 'invalid cron expression', code: 'invalid_cron' }]
  const kind = jobKinds.find((k) => k.kind === b.kind)
  for (const p of kind?.params || []) if (p.required && (b.params?.[p.key] === undefined || b.params?.[p.key] === '')) throw [400, { error: `invalid parameters: missing required parameter "${p.key}"`, code: 'invalid_params' }]
  Object.assign(s, { name: b.name.trim(), kind: b.kind, params: b.params || {}, cron: String(b.cron).trim(), enabled: b.enabled !== false, timeout_minutes: b.timeout_minutes || 120, updated: now(), orphaned: !kind })
  s.next_run = s.enabled && kind ? new Date(Date.now() + 36e5).toISOString() : null
  return s
}
function startRun(s, trigger) {
  if (s.running) throw [409, { error: 'a run is already active', code: 'running' }]
  const run = { id: Math.random().toString(16).slice(2, 10), schedule_id: s.id, kind: s.kind, trigger, started: now(), ok: null, message: '', log: [] }
  runHistory[s.id] = [run, ...(runHistory[s.id] || [])].slice(0, 20)
  s.last_run = { id: run.id, started: run.started, ok: null }
  s.running = true
  setTimeout(() => {
    const ok = s.kind !== 'core.update-check'
    run.finished = now(); run.ok = ok
    run.message = s.kind === 'core.compose-update' ? `${s.params.project}: up to date` : ok ? 'done' : 'repository sandschm/SimpleNAS not found'
    run.log = s.kind === 'core.compose-update' ? composeLog(s.params.project, false) : ['step 1', 'step 2']
    s.last_run = { id: run.id, started: run.started, finished: run.finished, ok, message: run.message }
    s.running = false
  }, 4000)
  return run.id
}
const files = { '': [{ name: 'Movies', is_dir: true, size: 0, mtime: 1733000000, mode: '-rwxrwx---' }, { name: 'Music', is_dir: true, size: 0, mtime: 1733000000, mode: '-rwxrwx---' }, { name: 'readme.txt', is_dir: false, size: 1234, mtime: 1733000000, mode: '-rw-rw----' }, { name: 'holiday.jpg', is_dir: false, size: 3400000, mtime: 1733000000, mode: '-rw-rw----' }], Movies: [{ name: 'film.mkv', is_dir: false, size: 4e9, mtime: 1733000000, mode: '-rw-rw----' }] }

// ---------------------------------------------------------------------------------------------- update / backups
const breaking = !!process.env.MOCK_UPGRADE
const update = {
  current: 'v0.2.0', arch: 'arm64', source: 'github', repo: 'sandschm/SimpleNAS', channel: 'stable', check: true, auto_install: false,
  checked_at: '2026-12-14T01:00:00Z', check_error: null,
  latest: { version: breaking ? 'v1.0.0' : 'v0.3.0', published: '2026-12-13T18:00:00Z', url: 'https://github.com/sandschm/SimpleNAS/releases/tag/v0.3.0', breaking, asset: `simplenas_${breaking ? 'v1.0.0' : 'v0.3.0'}_linux-arm64.tar.gz`,
    notes: '## Neu\n\n- Plugin-System mit Katalog, Upload und generischem Formular\n- Update aus der Oberfläche mit Backup und Rollback\n- Zeitplaner (API)\n\n## Behoben\n\n- Samba-Neustart nach Freigabe-Änderung dauerte zu lange\n- NFS-Export für Netze mit Präfix /8' + (breaking ? '\n\n## Breaking\n\n- Dokumentformat der Freigaben geändert (Migration 0002-share-plugins)' : '') },
  available: true, kind: breaking ? 'upgrade' : 'update',
  status: { phase: 'idle', ok: null, message: '', from: '', to: '', mode: 'update', started: null, updated: null, active: false, log: '/var/log/simplenas-install.log' },
  rollback_available: false,
}
let prevVersion = ''
function runUpdate(phases, { to, mode }) {
  if (update.status.active) throw [409, { error: 'an update is already running', code: 'update_running' }]
  const from = update.current
  update.status = { ...update.status, phase: phases[0], ok: null, message: '', from, to, mode, started: now(), updated: now(), active: true }
  let i = 0
  const step = () => {
    i++
    const st = update.status
    st.phase = phases[i]
    st.updated = now()
    st.message = { downloading: `Lade ${update.latest?.asset || 'Archiv'}`, verifying: 'SHA256SUMS geprüft', staging: 'Entpackt nach /var/lib/simplenas/update/' + to, planning: breaking ? '1 breaking Migration anstehend' : '2 Migrationen anstehend', backup: 'simplenas-backup-' + from + '-' + now().slice(0, 10).replace(/-/g, '') + '.tar.gz', packages: 'Keine neuen Pakete', binary: 'simplenas → simplenas.prev', host: 'Samba/NFS/Avahi/Firewall erneut angewendet', migrating: 'Applying 2 migrations', restarting: 'Warte auf GET /api/v1/public/info', done: `Aktualisiert von ${from} auf ${to}`, failed: 'install.sh exited with 1 (siehe Log)', upgrade_required: 'Breaking Migration 0002-share-plugins; mit --upgrade erneut starten', rolled_back: `Zurück auf ${to}` }[st.phase] || ''
    if (['done', 'failed', 'upgrade_required', 'rolled_back'].includes(st.phase)) {
      st.active = false
      st.ok = st.phase === 'done' || st.phase === 'rolled_back'
      if (st.phase === 'done') { prevVersion = from; update.current = to; update.latest = null; update.available = false; update.kind = null; update.rollback_available = true }
      if (st.phase === 'rolled_back') { update.current = to; update.rollback_available = false; update.latest = { version: from, published: now(), url: '', breaking: false, asset: `simplenas_${from}_linux-arm64.tar.gz`, notes: 'Erneut verfügbar nach Rollback.' }; update.available = true; update.kind = 'update' }
      return
    }
    setTimeout(step, 2000)
  }
  setTimeout(step, 2000)
}
const ALL = ['downloading', 'verifying', 'staging', 'planning', 'backup', 'packages', 'binary', 'host', 'migrating', 'restarting', 'done']
function installUpdate(version, upgrade, uploaded) {
  const to = version || update.latest?.version || 'v0.3.1'
  const isBreaking = (update.latest && update.latest.version === to && update.latest.breaking) || update.kind === 'upgrade'
  let phases = uploaded ? ALL.slice(2) : ALL
  if (isBreaking && !upgrade) phases = [...phases.slice(0, phases.indexOf('planning') + 1), 'upgrade_required']
  if (version === 'v9.9.9') phases = [...phases.slice(0, phases.indexOf('binary') + 1), 'failed']
  runUpdate(phases, { to, mode: upgrade ? 'upgrade' : 'update' })
}
let backups = [
  { name: 'simplenas-backup-v0.2.0-20261213-010203.tar.gz', path: '/var/lib/simplenas/backups/simplenas-backup-v0.2.0-20261213-010203.tar.gz', size: 184320, created: '2026-12-13T01:02:03Z', version: 'v0.2.0', reason: 'update', hostname: 'nas', has_ldap: true },
  { name: 'simplenas-backup-v0.1.9-20261201-230000.tar.gz', path: '/var/lib/simplenas/backups/simplenas-backup-v0.1.9-20261201-230000.tar.gz', size: 171008, created: '2026-12-01T23:00:00Z', version: 'v0.1.9', reason: 'manual', hostname: 'nas', has_ldap: true },
]

// ---------------------------------------------------------------------------------------------- routes
const routes = {
  'GET /public/info': () => ({ hostname: 'nas', version: 'mock', https: false, maintenance: process.env.MOCK_MAINTENANCE ? 'upgrade_required' : null, protocols: [1] }),
  'POST /auth/login': (b) => { session = b.username === 'alice' ? alice : admin; return { user: session, csrf: 'csrf' } },
  'POST /auth/logout': () => { session = null; return { ok: true } },
  'GET /auth/me': () => (session ? { user: session, csrf: 'csrf' } : [401, { error: 'login required', code: 'unauthenticated' }]),
  'GET /system/info': () => ({ hostname: 'nas', os: 'Ubuntu 24.04.2 LTS', os_id: 'ubuntu', kernel: '6.8.0-1020-raspi', arch: 'arm64', model: 'Raspberry Pi 5 Model B Rev 1.0', boot_time: 1733000000, ips: ['192.168.1.50'], version: 'mock', cpus: 4, memory_total: 8e9 }),
  'GET /system/stats': () => ({ timestamp: Date.now() / 1000, uptime: 345678, load: [0.42, 0.35, 0.3], cpu_percent: 12 + Math.random() * 20, mem_total: 8.4e9, mem_used: 2.1e9, mem_available: 6.3e9, swap_total: 0, swap_used: 0, temp_c: 48.3 + Math.random(), net_rx_bytes: 1e12, net_tx_bytes: 5e11, net_rx_rate: 2.3e6, net_tx_rate: 1.1e7, root_used: 12e9, root_total: 63e9 }),
  'GET /system/overview': () => ({ users: users.length, groups: groups.length, shares: shares.length, mounts, usb_disks: 3, disks: 5, containers: 3, containers_running: 2, samba: { running: true, sessions: 2 }, nfs: true, ldap_ok: true, services: { slapd: 'active', sssd: 'active', smbd: 'active', nmbd: 'active', 'nfs-server': 'active', docker: 'active', 'avahi-daemon': 'active', wsdd: 'inactive' } }),
  'GET /system/services': () => ['simplenas', 'slapd', 'sssd', 'smbd', 'nmbd', 'nfs-server', 'docker', 'avahi-daemon', 'bluetooth', 'wpa_supplicant', 'cups'].map((n, i) => ({ name: n, description: n + ' service', active: i > 8 ? 'inactive' : 'active', enabled: i > 8 ? 'disabled' : 'enabled', exists: n !== 'cups', core: i < 5 })),
  'GET /settings': () => ({ http: { enabled: true, port: 80, redirect_https: true }, https: { enabled: true, port: 443 }, samba: { workgroup: 'WORKGROUP', netbios_name: 'NAS', server_string: 'SimpleNAS', homes_share: true }, nfs: { default_clients: '' }, ldap: { base_dn: 'dc=simplenas,dc=lan', uri: 'ldaps://127.0.0.1', home_base: '/srv/homes', users_group: 'nas-users', admin_group: 'nas-admins', sudo_group: 'nas-sudo', docker_group: 'nas-docker' }, storage: { mount_base: '/media/simplenas' }, local_admin: { enabled: true, username: 'admin' }, session: { ttl_hours: 12 }, optional_services: [] }),
  'GET /settings/tls': () => ({ server: { subject: 'CN=nas,O=SimpleNAS', issuer: 'CN=NAS CA,O=SimpleNAS', not_before: '2026-01-01T00:00:00Z', not_after: '2028-04-01T00:00:00Z', dns_names: ['nas', 'nas.local', 'localhost'], ips: ['127.0.0.1', '192.168.1.50'], own_ca: true }, ca: {}, hosts: [] }),
  'GET /users': () => users, 'GET /groups': () => groups, 'GET /shares': () => shares,
  'POST /shares': (b) => { const sh = { id: 'a' + (shares.length + 1), fstype: 'ext4', posix_acl: true, exists: true, total: 2e12, used: 1e11, connect: connect(b.name, b.nfs), ...b, plugins: b.plugins || {} }; shares.push(sh); return { share: sh } },
  'GET /me/shares': () => shares.map((s) => ({ ...s, write: s.name !== 'Media' })),
  'GET /storage/devices': () => devices, 'GET /storage/mounts': () => mounts, 'GET /storage/raid': () => arrays,
  'GET /storage/filesystems': () => ({ filesystems: ['ext4', 'xfs', 'btrfs', 'zfs', 'ntfs', 'exfat', 'vfat'].map((t) => ({ type: t, available: t !== 'zfs', posix_acl: ['ext4', 'xfs', 'btrfs', 'zfs'].includes(t), note: t === 'zfs' ? 'kernel module required' : '' })), zfs: false, mdadm: true, mount_base: '/media/simplenas' }),
  'GET /storage/browse': (_, q) => { const p = q.get('path') || '/media/simplenas'; return { path: p, parent: path.posix.dirname(p), dirs: p === '/' ? [{ name: 'media', path: '/media' }, { name: 'srv', path: '/srv' }] : p.startsWith('/srv') ? [{ name: 'quarantine', path: '/srv/quarantine' }, { name: 'homes', path: '/srv/homes' }] : [{ name: 'data', path: '/media/simplenas/data' }, { name: 'stick', path: '/media/simplenas/stick' }] } },
  'GET /docker/info': () => ({ available: true, compose_dir: '/srv/compose', info: { version: '26.1.3', api_version: '1.45', containers: 3, containers_running: 2, images: dockerImages.length, compose_version: '2.27.1' } }),
  'GET /docker/images': () => imagesAnswer(),
  'POST /docker/images/prune': () => { const gone = dockerImages.filter((i) => !i.in_use); dockerImages = dockerImages.filter((i) => i.in_use); return { ok: true, removed: gone.length, reclaimed: gone.reduce((n, i) => n + i.size, 0) } },
  'POST /docker/projects': (b) => deployMock(b.name, b, true),
  'GET /plugins/dashboard': () => ({ tiles: pluginList.some((x) => x.id === 'clamav' && x.state === 'running') ? [{
    plugin: 'clamav', name: 'ClamAV', nav: { label: L('Virenschutz', 'Antivirus'), icon: 'shield-check' }, status: 'ok', items: [
      { label: L('Scanner', 'Scanner'), value: L('läuft', 'running'), detail: { en: 'ClamAV 1.5.5' }, status: 'ok', icon: 'shield-check' },
      { label: L('Signaturen', 'Signatures'), value: { en: '28211' }, detail: L('vor 2 Std.', '2 h ago'), status: 'ok', icon: 'database' },
      { label: L('Freigaben mit Zugriffsschutz', 'Shares protected on access'), value: { en: '2 / 3' }, detail: L('über den Kernel (fanotify)', 'through the kernel (fanotify)'), status: 'ok', icon: 'lock' },
      { label: L('Funde in 24 h', 'Detections in 24 h'), value: { en: '1' }, status: 'warn', icon: 'bug' },
      { label: L('In Quarantäne', 'In quarantine'), value: { en: '1' }, detail: L('Datei(en)', 'file(s)'), status: 'warn', icon: 'archive' },
    ],
  }] : [] }),
  'GET /docker/containers': () => ({ available: true, containers, projects }),
  'GET /jobs': () => ({ kinds: jobKinds }),
  'GET /schedules': () => ({ schedules: scheduleList }),
  'POST /schedules': (b) => { const sc = applySpec({ id: Math.random().toString(16).slice(2, 10), created: now(), last_run: null, running: false }, b); scheduleList.push(sc); return [201, sc] },
  'GET /files/roots': () => [{ id: 'home', name: 'Home (alice)', path: '/srv/homes/alice', writable: true, kind: 'home' }, { id: 'share:a1', name: 'Media', path: '/media/simplenas/data/media', writable: true, kind: 'share' }, { id: 'share:a3', name: 'Stick', path: '/media/simplenas/stick', writable: false, kind: 'share' }],
  'GET /files/list': (_, q) => files[q.get('path') || ''] || [],

  // plugins
  'GET /plugins': () => ({ plugins: pluginList, protocol: 1, catalog_configured: !process.env.MOCK_NO_CATALOG }),
  'GET /plugins/catalog': () => ({ plugins: catalogSrc.map((c) => { const inst = findPlugin(c.id); return { ...c, installed_version: inst ? inst.version : '', update_available: !!inst && inst.version !== c.version } }), error: null }),
  'POST /plugins/install': (b) => {
    if (b.url) return [202, startTask(b.url.split('/').pop().replace(/^simplenas-plugin-|[_.].*$/g, '') || 'external', { fail: b.sha256 ? '' : 'verifying', name: 'External' })]
    const c = catalogSrc.find((x) => x.id === b.id)
    if (!c) throw [404, { error: 'not in catalog', code: 'not_found' }]
    if (!c.installable) throw [400, { error: c.problems.join('; '), code: 'bad_request' }]
    return [202, startTask(c.id, { version: c.version, name: c.name })]
  },
  'POST /plugins/upload': () => [202, startTask('uploaded', { version: '0.0.1', name: 'Uploaded Plugin' })],
  'GET /system/update': () => update,
  'GET /public/update': () => ({ current: update.current, status: update.status }),
  'POST /system/update/check': () => { update.checked_at = now(); update.check_error = null; return update },
  'POST /system/update/install': (b) => { installUpdate(b.version, !!b.upgrade, false); return [202, { ok: true }] },
  'POST /system/update/upload': (_, q, __, req) => { installUpdate('', /name="upgrade"\r\n\r\ntrue/.test(req.rawBody || ''), true); return [202, { ok: true }] },
  'POST /system/update/rollback': () => { if (!update.rollback_available) throw [409, { error: 'no previous version', code: 'no_rollback' }]; runUpdate(['staging', 'binary', 'host', 'restarting', 'rolled_back'], { to: prevVersion || 'v0.2.0', mode: 'rollback' }); return [202, { ok: true }] },
  'GET /system/backups': () => ({ backups }),
  'POST /system/backups': (b) => { const ts = now(); const name = `simplenas-backup-${update.current}-${ts.slice(0, 19).replace(/[-:T]/g, '').replace(/^(\d{8})/, '$1-')}.tar.gz`; const bk = { name, path: '/var/lib/simplenas/backups/' + name, size: 180000 + Math.floor(Math.random() * 20000), created: ts, version: update.current, reason: b.reason || 'manual', hostname: 'nas', has_ldap: true }; backups.unshift(bk); return [201, bk] },
}
const dyn = [
  ['PUT', /^\/shares\/(?<id>[^/]+)$/, (b, _q, p) => { const i = shares.findIndex((s) => s.id === p.id); if (i < 0) throw [404, { error: 'not found', code: 'not_found' }]; shares[i] = { ...shares[i], ...b, plugins: b.plugins || shares[i].plugins || {} }; return { share: shares[i] } }],
  ['DELETE', /^\/shares\/(?<id>[^/]+)$/, (_b, _q, p) => { const i = shares.findIndex((s) => s.id === p.id); if (i >= 0) shares.splice(i, 1); return [204, null] }],
  ['GET', /^\/plugins\/tasks\/(?<id>[^/]+)$/, (_b, _q, p) => tasks[p.id] || [404, { error: 'task not found', code: 'not_found' }]],
  ['GET', /^\/plugins\/(?<id>[^/]+)$/, (_b, _q, p) => ({ plugin: pluginOrFail(p.id), manifest: { id: p.id, protocol: 1, exec: 'bin/' + p.id } })],
  ['GET', /^\/plugins\/(?<id>[^/]+)\/settings$/, (_b, _q, p) => { pluginOrFail(p.id); return { settings: maskSettings(p.id), schema: pluginSchemas[p.id] || [] } }],
  ['PUT', /^\/plugins\/(?<id>[^/]+)\/settings$/, (b, _q, p) => {
    pluginOrFail(p.id)
    const incoming = b.settings || {}
    if (p.id === 'clamav' && incoming.quarantine_dir && !String(incoming.quarantine_dir).startsWith('/')) throw [400, { error: 'must be an absolute path', code: 'invalid_settings', field: 'quarantine_dir' }]
    if (p.id === 'rclone' && incoming.remote === 'invalid') throw [400, { error: 'unknown remote "invalid" (rclone listremotes)', code: 'invalid_settings', field: 'remote' }]
    pluginSettings[p.id] = { ...(pluginSettings[p.id] || {}), ...incoming }
    return { settings: maskSettings(p.id), schema: pluginSchemas[p.id] || [] }
  }],
  ['POST', /^\/plugins\/(?<id>[^/]+)\/enable$/, (_b, _q, p) => { const pl = pluginOrFail(p.id); pl.enabled = true; pl.error = null; setState(pl, 'starting', pl.id === 'example' ? 'error' : 'running'); if (pl.id === 'example') setTimeout(() => (pl.error = 'Handshake fehlgeschlagen: Protokoll nicht unterstützt'), 2500); return { plugin: pl } }],
  ['POST', /^\/plugins\/(?<id>[^/]+)\/disable$/, (_b, _q, p) => { const pl = pluginOrFail(p.id); pl.enabled = false; pl.error = null; pl.state = 'stopped'; return { plugin: pl } }],
  ['POST', /^\/plugins\/(?<id>[^/]+)\/restart$/, (_b, _q, p) => { const pl = pluginOrFail(p.id); if (!pl.enabled) throw [409, { error: 'plugin is disabled', code: 'plugin_not_running' }]; setState(pl, 'restarting', 'running'); return { plugin: pl } }],
  ['DELETE', /^\/plugins\/(?<id>[^/]+)$/, (_b, q, p) => { const i = pluginList.findIndex((x) => x.id === p.id); if (i < 0) throw [404, { error: 'plugin not found', code: 'not_found' }]; pluginList.splice(i, 1); if (q.get('purge') === 'true') delete pluginSettings[p.id]; return [204, null] }],
  ['GET', /^\/plugins\/(?<id>[^/]+)\/log$/, (_b, q, p) => { pluginOrFail(p.id); return { lines: pluginLogs(p.id).slice(-Number(q.get('tail') || 200)) } }],
  ['GET', /^\/plugins\/(?<id>[^/]+)\/api\/status$/, (_b, _q, p, req) => ({ ok: true, plugin: p.id, user: req.headers['x-simplenas-user'] || (session && session.username), message: 'Hello from the plugin process', last_sync: '2026-12-11T03:00:00Z', remotes: ['gdrive', 'onedrive'] })],
  ['GET', /^\/schedules\/(?<id>[^/]+)$/, (_b, _q, p) => scheduleOrFail(p.id)],
  ['PUT', /^\/schedules\/(?<id>[^/]+)$/, (b, _q, p) => applySpec(scheduleOrFail(p.id), b)],
  ['DELETE', /^\/schedules\/(?<id>[^/]+)$/, (_b, _q, p) => { const i = scheduleList.findIndex((x) => x.id === p.id); if (i < 0) throw [404, { error: 'schedule not found', code: 'not_found' }]; scheduleList.splice(i, 1); delete runHistory[p.id]; return [204, null] }],
  ['POST', /^\/schedules\/(?<id>[^/]+)\/run$/, (_b, _q, p) => [202, { run_id: startRun(scheduleOrFail(p.id), 'manual') }]],
  ['GET', /^\/schedules\/(?<id>[^/]+)\/runs$/, (_b, _q, p) => { scheduleOrFail(p.id); return { runs: runHistory[p.id] || [] } }],
  ['POST', /^\/docker\/projects\/(?<name>[^/]+)\/update$/, (b, _q, p) => {
    const pr = projects.find((x) => x.name === decodeURIComponent(p.name))
    if (!pr) throw [404, { error: `compose project not found: "${p.name}"`, code: 'not_found' }]
    if (!pr.updatable) throw [400, { error: 'compose project has no config files', code: 'not_updatable' }]
    if (p.name === 'fail') throw [500, { error: 'docker compose pull failed: exit status 1', code: 'compose_failed', log: composeLog(p.name, false).slice(0, 2).concat(['Error response from daemon: manifest unknown', 'error: exit status 1']).join('\n') }]
    const log = composeLog(pr.name, true).concat(b.prune ? ['$ docker image prune -f', 'Total reclaimed space: 212.4MB'] : []).join('\n')
    return { ok: true, log }
  }],
  ['DELETE', /^\/docker\/images\/(?<id>[^/]+)$/, (_b, _q, p) => {
    const id = decodeURIComponent(p.id)
    const img = dockerImages.find((i) => i.id === id)
    if (!img) throw [404, { error: `image not found: "${id}"`, code: 'not_found' }]
    if (img.in_use) throw [409, { error: `image is in use by ${img.containers.join(', ')}`, code: 'in_use' }]
    dockerImages = dockerImages.filter((i) => i !== img)
    return { ok: true }
  }],
  ['GET', /^\/docker\/projects\/(?<name>[^/]+)\/compose$/, (_b, _q, p) => { const pr = projectOrFail(p.name); return { name: pr.name, dir: pr.working_dir, file: pr.config_files[0], ...composeFiles[pr.name] } }],
  ['PUT', /^\/docker\/projects\/(?<name>[^/]+)\/compose$/, (b, _q, p) => { projectOrFail(p.name); return deployMock(p.name, b, false) }],
  ['DELETE', /^\/docker\/projects\/(?<name>[^/]+)$/, (_b, q, p) => {
    const pr = projectOrFail(p.name)
    const dir = pr.working_dir
    const log = [`$ docker compose -p ${pr.name} -f ${dir}/compose.yaml --project-directory ${dir} down --remove-orphans${q.get('volumes') === '1' ? ' --volumes' : ''}`, ...pr.containers.map((c) => ` Container ${c.name} Removed`), ` Network ${pr.name}_default Removed`]
    pr.containers = []; pr.running = 0; pr.updatable = false
    if (q.get('files') === '1') { projects.splice(projects.indexOf(pr), 1); delete composeFiles[pr.name]; log.push(`removed ${dir}/compose.yaml`) }
    return { ok: true, log: log.join('\n') }
  }],
  ['GET', /^\/system\/backups\/(?<name>[^/]+)$/, (_b, _q, p) => { if (!backups.find((x) => x.name === p.name)) throw [404, { error: 'not found', code: 'not_found' }]; return ['download', p.name] }],
  ['DELETE', /^\/system\/backups\/(?<name>[^/]+)$/, (_b, _q, p) => { backups = backups.filter((x) => x.name !== p.name); return [204, null] }],
]
function match(method, pathname) {
  const key = `${method} ${pathname}`
  if (routes[key]) return { h: routes[key], params: {} }
  for (const [m, re, h] of dyn) {
    if (m !== method) continue
    const r = re.exec(pathname)
    if (r) return { h, params: r.groups || {} }
  }
  return null
}

// A tiny plugin UI for the iframe mode: same origin, talks to the proxied plugin API.
const pluginUiPage = (id) => `<!doctype html><html lang="de"><head><meta charset="utf-8"><title>${id} UI</title>
<style>body{font:14px ui-sans-serif,system-ui,sans-serif;margin:0;padding:1.2rem;color:#0f172a;background:#fff}@media(prefers-color-scheme:dark){body{color:#e5e7eb;background:#121a2b}}
.box{border:1px solid rgba(127,127,127,.3);border-radius:12px;padding:1rem;max-width:560px}code{font-family:ui-monospace,monospace}button{font:inherit;padding:.4rem .8rem;border-radius:8px;border:1px solid rgba(127,127,127,.5);background:transparent;color:inherit;cursor:pointer}</style></head>
<body><div class="box"><h2 style="margin-top:0">Plugin-Oberfläche: ${id}</h2><p>Diese Seite wird vom Plugin-Paket unter <code>/plugins/${id}/ui/</code> ausgeliefert und spricht über <code>/api/v1/plugins/${id}/api/…</code> mit dem Plugin-Prozess.</p>
<button id="b">Status laden</button><pre id="o" style="white-space:pre-wrap"></pre></div>
<script>document.getElementById('b').onclick=async()=>{const r=await fetch('/api/v1/plugins/${id}/api/status',{credentials:'same-origin'});document.getElementById('o').textContent=JSON.stringify(await r.json(),null,2)};document.getElementById('b').click()</script></body></html>`

const mime = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.json': 'application/json', '.woff2': 'font/woff2' }
http.createServer((req, res) => {
  const url = new URL(req.url, 'http://x')
  if (url.pathname.startsWith('/api/v1/')) {
    let body = ''
    req.on('data', (c) => (body += c))
    req.on('end', () => {
      req.rawBody = body
      const m = match(req.method, url.pathname.slice(7))
      let handler = m?.h
      if (!handler && req.method !== 'GET') handler = () => ({ ok: true })
      if (!handler) { res.writeHead(404, { 'Content-Type': 'application/json' }); return res.end(JSON.stringify({ error: 'not found', code: 'not_found' })) }
      let parsed = {}
      if (body && (req.headers['content-type'] || '').includes('application/json')) { try { parsed = JSON.parse(body) } catch { parsed = {} } }
      let out, status = 200
      try { out = handler(parsed, url.searchParams, m?.params || {}, req) } catch (e) { if (Array.isArray(e)) out = e; else { console.error(e); out = [500, { error: String(e), code: 'internal' }] } }
      if (Array.isArray(out) && out[0] === 'download') { res.writeHead(200, { 'Content-Type': 'application/gzip', 'Content-Disposition': `attachment; filename="${out[1]}"` }); return res.end(Buffer.from('mock backup archive')) }
      if (Array.isArray(out) && typeof out[0] === 'number') [status, out] = out
      if (status === 204) { res.writeHead(204); return res.end() }
      res.writeHead(status, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify(out))
    })
    return
  }
  const ui = /^\/plugins\/(?<id>[a-z][a-z0-9-]*)\/ui\//.exec(url.pathname)
  if (ui) {
    if (!findPlugin(ui.groups.id)) { res.writeHead(404, { 'Content-Type': 'text/plain' }); return res.end('plugin not found') }
    res.writeHead(200, { 'Content-Type': 'text/html', 'X-Frame-Options': 'SAMEORIGIN' })
    return res.end(pluginUiPage(ui.groups.id))
  }
  let p = path.join(dist, decodeURIComponent(url.pathname))
  if (!fs.existsSync(p) || fs.statSync(p).isDirectory()) p = path.join(dist, 'index.html')
  res.writeHead(200, { 'Content-Type': mime[path.extname(p)] || 'application/octet-stream' })
  fs.createReadStream(p).pipe(res)
}).listen(8080, () => console.log('mock SimpleNAS on http://localhost:8080 (login: admin/any or alice/any)'))
