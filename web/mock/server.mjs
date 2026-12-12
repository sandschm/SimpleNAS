// Minimal mock of the SimpleNAS API for frontend development without a Pi.
// Usage: node mock/server.mjs  (serves ../dist + /api/v1 on :8080)
//        VITE_API_TARGET=http://localhost:8080 npm run dev   (hot reload)
import http from 'node:http'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const dist = path.join(path.dirname(fileURLToPath(import.meta.url)), '..', 'dist')
const admin = { username: 'admin', display_name: 'Local administrator', role: 'admin', groups: [], uid: 0, gid: 0, local: true }
const alice = { username: 'alice', display_name: 'Alice Example', role: 'user', groups: ['nas-users', 'family'], uid: 10000, gid: 10000, home: '/srv/homes/alice', local: false }
let session = null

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
  { id: 'a1', name: 'Media', path: '/media/simplenas/data/media', comment: 'Movies and music', enabled: true, browseable: true, guest_ok: false, guest_access: 'ro', acl: [{ subject: 'group:family', access: 'rw' }, { subject: 'user:bob', access: 'ro' }], smb: true, nfs: true, nfs_clients: [{ host: '192.168.1.0/24', access: 'rw' }], time_machine: false, time_machine_max_gb: 0, recycle_bin: true, mount_id: 'm1', fstype: 'ext4', posix_acl: true, exists: true, total: 2e12, used: 1.2e12, connect: connect('Media', true) },
  { id: 'a2', name: 'TimeMachine', path: '/media/simplenas/data/tm', comment: '', enabled: true, browseable: true, guest_ok: false, guest_access: 'ro', acl: [{ subject: 'user:alice', access: 'rw' }], smb: true, nfs: false, nfs_clients: [], time_machine: true, time_machine_max_gb: 500, recycle_bin: false, mount_id: 'm1', fstype: 'ext4', posix_acl: true, exists: true, total: 2e12, used: 1.2e12, connect: connect('TimeMachine') },
  { id: 'a3', name: 'Stick', path: '/media/simplenas/stick', comment: 'USB stick', enabled: true, browseable: true, guest_ok: true, guest_access: 'rw', acl: [], smb: true, nfs: false, nfs_clients: [], time_machine: false, time_machine_max_gb: 0, recycle_bin: false, mount_id: 'm2', fstype: 'vfat', posix_acl: false, exists: true, total: 64e9, used: 10e9, connect: connect('Stick') },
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
const projects = [{ name: 'media', containers: containers.slice(0, 2), running: 1 }, { name: '', containers: [containers[2]], running: 1 }]
const files = { '': [{ name: 'Movies', is_dir: true, size: 0, mtime: 1733000000, mode: '-rwxrwx---' }, { name: 'Music', is_dir: true, size: 0, mtime: 1733000000, mode: '-rwxrwx---' }, { name: 'readme.txt', is_dir: false, size: 1234, mtime: 1733000000, mode: '-rw-rw----' }, { name: 'holiday.jpg', is_dir: false, size: 3400000, mtime: 1733000000, mode: '-rw-rw----' }], Movies: [{ name: 'film.mkv', is_dir: false, size: 4e9, mtime: 1733000000, mode: '-rw-rw----' }] }

const routes = {
  'GET /public/info': () => ({ hostname: 'nas', version: 'mock', https: false }),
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
  'GET /me/shares': () => shares.map((s) => ({ ...s, write: s.name !== 'Media' })),
  'GET /storage/devices': () => devices, 'GET /storage/mounts': () => mounts, 'GET /storage/raid': () => arrays,
  'GET /storage/filesystems': () => ({ filesystems: ['ext4', 'xfs', 'btrfs', 'zfs', 'ntfs', 'exfat', 'vfat'].map((t) => ({ type: t, available: t !== 'zfs', posix_acl: ['ext4', 'xfs', 'btrfs', 'zfs'].includes(t), note: t === 'zfs' ? 'kernel module required' : '' })), zfs: false, mdadm: true, mount_base: '/media/simplenas' }),
  'GET /storage/browse': () => ({ path: '/media/simplenas', parent: '/media', dirs: [{ name: 'data', path: '/media/simplenas/data' }, { name: 'stick', path: '/media/simplenas/stick' }] }),
  'GET /docker/info': () => ({ available: true, info: { version: '26.1.3', api_version: '1.45', containers: 3, containers_running: 2, images: 12, compose_version: '2.27.1' } }),
  'GET /docker/containers': () => ({ available: true, containers, projects }),
  'GET /files/roots': () => [{ id: 'home', name: 'Home (alice)', path: '/srv/homes/alice', writable: true, kind: 'home' }, { id: 'share:a1', name: 'Media', path: '/media/simplenas/data/media', writable: true, kind: 'share' }, { id: 'share:a3', name: 'Stick', path: '/media/simplenas/stick', writable: false, kind: 'share' }],
  'GET /files/list': (_, q) => files[q.get('path') || ''] || [],
}
const mime = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.json': 'application/json', '.woff2': 'font/woff2' }
http.createServer((req, res) => {
  const url = new URL(req.url, 'http://x')
  if (url.pathname.startsWith('/api/v1/')) {
    let body = ''
    req.on('data', (c) => (body += c))
    req.on('end', () => {
      const key = `${req.method} ${url.pathname.slice(7)}`
      let handler = routes[key]
      if (!handler && req.method !== 'GET') handler = () => ({ ok: true })
      if (!handler) { res.writeHead(404, { 'Content-Type': 'application/json' }); return res.end(JSON.stringify({ error: 'not found', code: 'not_found' })) }
      let out = handler(body ? JSON.parse(body) : {}, url.searchParams)
      let status = 200
      if (Array.isArray(out) && typeof out[0] === 'number') [status, out] = out
      res.writeHead(status, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify(out))
    })
    return
  }
  let p = path.join(dist, decodeURIComponent(url.pathname))
  if (!fs.existsSync(p) || fs.statSync(p).isDirectory()) p = path.join(dist, 'index.html')
  res.writeHead(200, { 'Content-Type': mime[path.extname(p)] || 'application/octet-stream' })
  fs.createReadStream(p).pipe(res)
}).listen(8080, () => console.log('mock SimpleNAS on http://localhost:8080 (login: admin/any or alice/any)'))
