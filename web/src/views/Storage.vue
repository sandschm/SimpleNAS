<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { api, ApiError } from '@/api'
import { toast } from '@/composables/toast'
import { confirmDialog } from '@/composables/confirm'
import { apiErrorText } from '@/i18n'
import { fmtBytes, pct } from '@/utils'
import Modal from '@/components/ui/Modal.vue'
import UsbWizard from '@/components/UsbWizard.vue'
import ShareEditor from '@/components/ShareEditor.vue'
import { HardDrive, Usb, RefreshCw, Plus, Trash2, ArrowUpFromLine, Share2, Layers, Network, Database, TriangleAlert, Link, Unlink, Eraser } from 'lucide-vue-next'

const { t } = useI18n()
const tab = ref<'disks' | 'mounts' | 'raid' | 'remote' | 'zfs'>('disks')
const devices = ref<any[]>([])
const mounts = ref<any[]>([])
const arrays = ref<any[]>([])
const zfs = ref<any>({ available: false, pools: [], importable: [] })
const caps = ref<any>({ filesystems: [], mdadm: true, zfs: false, mount_base: '/media/simplenas' })
const wizard = ref(false)
const shareFor = ref<any>(null)
let timer: any

async function load() {
  try {
    const [d, m, c] = await Promise.all([api.get('/storage/devices'), api.get('/storage/mounts'), api.get('/storage/filesystems')])
    devices.value = d
    mounts.value = m
    caps.value = c
    if (c.mdadm) arrays.value = await api.get('/storage/raid')
    if (c.zfs) zfs.value = await api.get('/storage/zfs')
  } catch (e) {
    toast.error(apiErrorText(e))
  }
}
onMounted(() => { load(); timer = setInterval(load, 8000) })
onUnmounted(() => clearInterval(timer))

const localMounts = computed(() => mounts.value.filter((m) => m.kind === 'disk' || m.kind === 'zfs'))
const remoteMounts = computed(() => mounts.value.filter((m) => m.kind === 'nfs' || m.kind === 'cifs'))
function leaves(d: any): any[] { return d.children?.length ? d.children.flatMap(leaves) : [d] }
function mountOf(dev: any) { return mounts.value.find((m) => dev.uuid && m.source === 'UUID=' + dev.uuid) }

// mount existing fs
const mountDlg = reactive({ open: false, dev: null as any, name: '', readOnly: false, busy: false })
function openMount(dev: any) { Object.assign(mountDlg, { open: true, dev, name: (dev.label || dev.name).toLowerCase().replace(/[^a-z0-9_-]+/g, '-'), readOnly: false }) }
async function doMount() {
  mountDlg.busy = true
  try {
    const m = await api.post('/storage/mounts', { kind: 'disk', device: mountDlg.dev.path, name: mountDlg.name, read_only: mountDlg.readOnly })
    toast.success(t('storage.mountCreated', { path: m.mountpoint }))
    mountDlg.open = false
    await load()
  } catch (e) { toast.error(apiErrorText(e)) } finally { mountDlg.busy = false }
}
async function activate(m: any, on: boolean) {
  try { await api.post(`/storage/mounts/${m.id}/${on ? 'mount' : 'unmount'}`); await load() } catch (e) { toast.error(apiErrorText(e)) }
}
async function removeMount(m: any) {
  let shares: string[] = []
  try { shares = (await api.get('/shares')).filter((s: any) => s.mount_id === m.id || s.path === m.mountpoint || s.path.startsWith(m.mountpoint + '/')).map((s: any) => s.name) } catch { /* ignore */ }
  const isUsb = m.kind === 'disk' && !!findDisk(m.device)?.usb
  const msg = t('storage.removeMountConfirm', { name: m.name }) + (shares.length ? '\n\n' + t('storage.removeMountShares', { shares: shares.join(', ') }) : '')
  const r = await confirmDialog({ title: t('storage.removeMount'), message: msg, danger: true, confirmText: t('common.remove'), checkbox: isUsb ? t('storage.alsoEject') : undefined })
  if (!r.ok) return
  try {
    const res = await api.del(`/storage/mounts/${m.id}?remove_shares=1&export=1${r.checked ? '&eject=1' : ''}`)
    toast.success(res.ejected ? t('storage.ejected') : t('storage.mountRemoved'))
    if (res.eject_error) toast.warning(res.eject_error)
    await load()
  } catch (e) {
    if (e instanceof ApiError && e.code === 'shares_in_use') toast.error(t('storage.sharesInUse') + ': ' + e.data.shares.join(', '))
    else toast.error(apiErrorText(e))
  }
}
function findDisk(devPath?: string) {
  if (!devPath) return null
  for (const d of devices.value) if (d.path === devPath || leaves(d).some((l) => l.path === devPath)) return d
  return null
}
async function eject(d: any) {
  const r = await confirmDialog({ title: t('storage.eject'), message: t('storage.ejectConfirm', { dev: d.path }), confirmText: t('storage.eject') })
  if (!r.ok) return
  try { await api.post('/storage/eject', { device: d.path }); toast.success(t('storage.ejected')); await load() } catch (e) { toast.error(apiErrorText(e)) }
}

// format
const fmt = reactive({ open: false, dev: null as any, fstype: 'ext4', label: '', busy: false, typed: '' })
function openFormat(dev: any) { Object.assign(fmt, { open: true, dev, fstype: 'ext4', label: (dev.label || 'data').replace(/[^A-Za-z0-9_-]/g, '').slice(0, 16), typed: '' }) }
async function doFormat() {
  fmt.busy = true
  try {
    const r = await api.post('/storage/format', { device: fmt.dev.path, fstype: fmt.fstype, label: fmt.label, name: fmt.label })
    toast.success(t('storage.formatDone', { dev: r.device, fs: r.fstype }))
    fmt.open = false
    await load()
  } catch (e) { toast.error(apiErrorText(e)) } finally { fmt.busy = false }
}

// raid
const raidDlg = reactive({ open: false, name: 'raid', level: '1', devices: [] as string[], spares: 0, busy: false })
const eligible = computed(() => devices.value.filter((d) => d.type === 'disk' && !d.system && !d.in_use && !leaves(d).some((l) => l.mountpoints?.length)))
const levelMin: Record<string, number> = { '0': 2, '1': 2, '5': 3, '6': 4, '10': 4 }
async function createRaid() {
  const r = await confirmDialog({ title: t('storage.newRaid'), message: t('storage.raidWarning') + '\n' + raidDlg.devices.join(', '), danger: true, confirmText: t('common.create') })
  if (!r.ok) return
  raidDlg.busy = true
  try {
    const a = await api.post('/storage/raid', { name: raidDlg.name, level: raidDlg.level, devices: raidDlg.devices, spares: Number(raidDlg.spares) })
    toast.success(t('storage.raidCreated', { name: a.path }))
    raidDlg.open = false
    await load()
  } catch (e) { toast.error(apiErrorText(e)) } finally { raidDlg.busy = false }
}
async function stopRaid(a: any) {
  const r = await confirmDialog({ title: t('storage.raidStop'), message: t('storage.raidStopConfirm', { name: a.path }), danger: true, confirmText: t('storage.raidStop'), checkbox: t('storage.raidZero'), typeToConfirm: a.name })
  if (!r.ok) return
  try { await api.del(`/storage/raid/${a.name}?zero=${r.checked ? 1 : 0}`); toast.success(t('storage.raidStopped')); await load() } catch (e) { toast.error(apiErrorText(e)) }
}
function raidDeviceNode(a: any) { return devices.value.find((d) => d.path === a.path) }

// remote
const rem = reactive({ open: false, kind: 'nfs', server: '', path: '', name: '', username: '', password: '', domain: '', readOnly: false, busy: false })
async function addRemote() {
  rem.busy = true
  try {
    await api.post('/storage/mounts', { kind: rem.kind, server: rem.server, path: rem.path, name: rem.name, username: rem.username, password: rem.password, domain: rem.domain, read_only: rem.readOnly })
    toast.success(t('storage.remoteAdded'))
    rem.open = false
    Object.assign(rem, { server: '', path: '', name: '', username: '', password: '', domain: '' })
    await load()
  } catch (e) { toast.error(apiErrorText(e)) } finally { rem.busy = false }
}
// zfs
async function importPool(name: string) {
  try { await api.post('/storage/zfs/import', { pool: name }); toast.success(t('storage.imported')); await load() } catch (e) { toast.error(apiErrorText(e)) }
}
async function managePool(p: any) {
  try { await api.post('/storage/mounts', { kind: 'zfs', pool: p.name, name: p.name }); await load(); tab.value = 'mounts' } catch (e) { toast.error(apiErrorText(e)) }
}
</script>

<template>
  <div class="flex between flex-wrap">
    <div class="tabs">
      <button :class="{ active: tab === 'disks' }" @click="tab = 'disks'">{{ t('storage.tabDisks') }}</button>
      <button :class="{ active: tab === 'mounts' }" @click="tab = 'mounts'">{{ t('storage.tabMounts') }} ({{ localMounts.length }})</button>
      <button :class="{ active: tab === 'raid' }" @click="tab = 'raid'">{{ t('storage.tabRaid') }}</button>
      <button :class="{ active: tab === 'remote' }" @click="tab = 'remote'">{{ t('storage.tabRemote') }} ({{ remoteMounts.length }})</button>
      <button v-if="caps.zfs" :class="{ active: tab === 'zfs' }" @click="tab = 'zfs'">{{ t('storage.tabZfs') }}</button>
    </div>
    <div class="flex">
      <button class="btn" @click="load"><RefreshCw /></button>
      <button class="btn primary" @click="wizard = true"><Usb /> {{ t('storage.shareUsb') }}</button>
    </div>
  </div>

  <!-- DISKS -->
  <div v-if="tab === 'disks'" class="col gap-2">
    <div v-for="d in devices" :key="d.path" class="card">
      <div class="flex between flex-wrap">
        <div class="tile">
          <div class="ico" :style="d.usb ? '--c1:#34d399;--c2:#059669' : d.type.startsWith('raid') ? '--c1:#a78bfa;--c2:#7c3aed' : ''"><Usb v-if="d.usb" /><Layers v-else-if="d.type.startsWith('raid')" /><HardDrive v-else /></div>
          <div>
            <div class="bold">{{ d.vendor }} {{ d.model || d.name }} <code>{{ d.path }}</code></div>
            <div class="xs muted">{{ fmtBytes(d.size) }} · {{ d.tran || d.type }}<template v-if="d.serial"> · SN {{ d.serial }}</template></div>
          </div>
        </div>
        <div class="chip-list">
          <span v-if="d.system" class="badge danger">{{ t('storage.systemDisk') }}</span>
          <span v-if="d.usb" class="badge success">USB</span>
          <span v-if="d.removable" class="badge">{{ t('storage.removable') }}</span>
          <button v-if="d.usb && !d.system && !d.in_use" class="btn sm" @click="eject(d)"><ArrowUpFromLine /> {{ t('storage.eject') }}</button>
          <button v-if="!d.system && !d.in_use && !d.raid_member" class="btn sm danger-text" @click="openFormat(d)"><Eraser /> {{ t('storage.format') }}</button>
        </div>
      </div>
      <table class="tbl mt-2" v-if="leaves(d).length">
        <tbody>
          <tr v-for="p in leaves(d)" :key="p.path">
            <td class="mono small" style="width: 160px">{{ p.path }}</td>
            <td class="small">{{ fmtBytes(p.size) }}</td>
            <td>
              <span v-if="p.raid_member" class="badge accent">{{ t('storage.raidMember') }}</span>
              <span v-else-if="p.zfs_member" class="badge accent">{{ t('storage.zfsMember') }}</span>
              <span v-else-if="p.fstype" class="badge">{{ p.fstype }}</span>
              <span v-else class="badge warn">{{ t('storage.noFs') }}</span>
              <span v-if="p.label" class="small"> {{ p.label }}</span>
            </td>
            <td class="small">
              <template v-if="p.mountpoints?.length"><span class="dot on" /> {{ p.mountpoints.join(', ') }}</template>
              <span v-else class="muted">{{ t('storage.unmounted') }}</span>
              <span v-if="mountOf(p)" class="badge success" style="margin-left: 0.4rem"><Link /> {{ t('storage.managed') }}: {{ mountOf(p).name }}</span>
            </td>
            <td class="actions">
              <template v-if="!p.system && p.fstype && !p.raid_member && !p.zfs_member && p.fstype !== 'swap'">
                <button v-if="!p.mountpoints?.length && !mountOf(p)" class="btn sm" @click="openMount(p)"><Link /> {{ t('storage.mount') }}</button>
                <button v-if="mountOf(p) && mountOf(p).mounted" class="btn sm" @click="shareFor = mountOf(p)"><Share2 /> {{ t('shares.newShare') }}</button>
              </template>
              <button v-if="!p.system && p.type === 'part' && !p.mountpoints?.length && !p.raid_member && !mountOf(p)" class="btn sm ghost danger-text" @click="openFormat(p)"><Eraser /></button>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
    <div v-if="!devices.length" class="card empty"><HardDrive /><div>{{ t('common.noData') }}</div></div>
  </div>

  <!-- MOUNTS -->
  <div v-else-if="tab === 'mounts'" class="card pad-0">
    <table class="tbl">
      <thead><tr><th>{{ t('common.name') }}</th><th>{{ t('storage.source') }}</th><th>{{ t('storage.filesystem') }}</th><th>{{ t('common.status') }}</th><th>{{ t('common.used') }}</th><th></th></tr></thead>
      <tbody>
        <tr v-for="m in localMounts" :key="m.id">
          <td><div class="bold">{{ m.name }}</div><div class="xs mono muted">{{ m.mountpoint }}</div></td>
          <td class="small mono">{{ m.device || m.source }}</td>
          <td><span class="badge" :class="m.posix_acl ? '' : 'warn'">{{ m.fstype }}</span></td>
          <td class="small">
            <span v-if="m.mounted" class="flex"><span class="dot on" /> {{ t('storage.mounted') }}</span>
            <span v-else-if="!m.present" class="flex warn-text"><span class="dot warn" /> {{ t('storage.missing') }}</span>
            <span v-else class="flex muted"><span class="dot off" /> {{ t('storage.unmounted') }} <span v-if="m.status" class="xs">({{ m.status }})</span></span>
          </td>
          <td style="min-width: 160px"><template v-if="m.mounted"><div class="bar" :class="{ warn: pct(m.used, m.total) > 80, danger: pct(m.used, m.total) > 92 }"><span :style="{ width: pct(m.used, m.total) + '%' }" /></div><div class="xs muted">{{ fmtBytes(m.used) }} / {{ fmtBytes(m.total) }}</div></template></td>
          <td class="actions">
            <button v-if="m.mounted" class="btn sm" @click="shareFor = m"><Share2 /> {{ t('shares.newShare') }}</button>
            <button v-if="m.mounted" class="btn sm icon ghost" :title="t('storage.unmount')" @click="activate(m, false)"><Unlink /></button>
            <button v-else-if="m.present" class="btn sm icon ghost" :title="t('storage.mount')" @click="activate(m, true)"><Link /></button>
            <button class="btn sm icon ghost danger-text" :title="t('storage.removeMount')" @click="removeMount(m)"><Trash2 /></button>
          </td>
        </tr>
        <tr v-if="!localMounts.length"><td colspan="6" class="empty"><Database /><div>{{ t('storage.noMounts') }}</div></td></tr>
      </tbody>
    </table>
  </div>

  <!-- RAID -->
  <div v-else-if="tab === 'raid'" class="col gap-2">
    <div v-if="!caps.mdadm" class="alert warn"><TriangleAlert /> {{ t('storage.mdadmMissing') }}</div>
    <div class="flex between"><h2>{{ t('storage.raid') }}</h2><button class="btn primary" :disabled="!caps.mdadm" @click="raidDlg.open = true; raidDlg.devices = []"><Plus /> {{ t('storage.newRaid') }}</button></div>
    <div v-for="a in arrays" :key="a.name" class="card">
      <div class="flex between flex-wrap">
        <div class="tile"><div class="ico" style="--c1:#a78bfa;--c2:#7c3aed"><Layers /></div>
          <div><div class="bold">{{ a.label || a.name }} <code>{{ a.path }}</code> <span class="badge accent">{{ a.level }}</span></div>
            <div class="xs muted">{{ fmtBytes(a.size) }} · {{ t('storage.raidState') }}: <span :class="a.degraded ? 'danger-text bold' : ''">{{ a.state }}</span> · {{ a.fstype || t('storage.noFs') }}<template v-if="a.mountpoint"> · {{ a.mountpoint }}</template></div></div></div>
        <div class="flex">
          <button v-if="a.fstype && !a.mountpoint && !a.managed" class="btn sm" @click="openMount(raidDeviceNode(a) || { path: a.path, name: a.name, label: a.label })"><Link /> {{ t('storage.mount') }}</button>
          <button v-if="!a.fstype && !a.mountpoint" class="btn sm" @click="openFormat(raidDeviceNode(a) || { path: a.path, size: a.size, label: a.label })"><Eraser /> {{ t('storage.format') }}</button>
          <button class="btn sm danger-text" :disabled="!!a.mountpoint" @click="stopRaid(a)"><Trash2 /> {{ t('storage.raidStop') }}</button>
        </div>
      </div>
      <div v-if="a.sync" class="mt-2"><div class="bar"><span :style="{ width: a.sync.percent + '%' }" /></div><div class="xs muted mt-1">{{ t('storage.raidSync', { action: a.sync.action, pct: a.sync.percent, finish: a.sync.finish }) }}</div></div>
      <div class="chip-list mt-2"><span v-for="(m, i) in a.devices" :key="i" class="badge" :class="m.state.includes('faulty') || m.state === 'removed' ? 'danger' : m.state.includes('spare') ? 'warn' : 'success'">{{ m.path || '–' }} · {{ m.state }}</span></div>
    </div>
    <div v-if="!arrays.length" class="card empty"><Layers /><div>{{ t('storage.noRaid') }}</div></div>
  </div>

  <!-- REMOTE -->
  <div v-else-if="tab === 'remote'" class="col gap-2">
    <div class="flex between"><h2>{{ t('storage.remote') }}</h2><button class="btn primary" @click="rem.open = true"><Plus /> {{ t('storage.newRemote') }}</button></div>
    <div class="card pad-0">
      <table class="tbl">
        <thead><tr><th>{{ t('common.name') }}</th><th>{{ t('storage.source') }}</th><th>{{ t('storage.kind') }}</th><th>{{ t('common.status') }}</th><th>{{ t('common.used') }}</th><th></th></tr></thead>
        <tbody>
          <tr v-for="m in remoteMounts" :key="m.id">
            <td><div class="bold">{{ m.name }}</div><div class="xs mono muted">{{ m.mountpoint }}</div></td>
            <td class="small mono">{{ m.source }}<div v-if="m.username" class="xs muted">{{ m.username }}</div></td>
            <td><span class="badge accent">{{ m.kind.toUpperCase() }}</span></td>
            <td class="small"><span v-if="m.mounted" class="flex"><span class="dot on" /> {{ t('storage.mounted') }}</span><span v-else class="flex muted"><span class="dot" /> automount</span></td>
            <td style="min-width: 160px"><template v-if="m.mounted"><div class="bar"><span :style="{ width: pct(m.used, m.total) + '%' }" /></div><div class="xs muted">{{ fmtBytes(m.used) }} / {{ fmtBytes(m.total) }}</div></template></td>
            <td class="actions">
              <button class="btn sm" @click="shareFor = m"><Share2 /> {{ t('shares.newShare') }}</button>
              <button class="btn sm icon ghost danger-text" @click="removeMount(m)"><Trash2 /></button>
            </td>
          </tr>
          <tr v-if="!remoteMounts.length"><td colspan="6" class="empty"><Network /><div>{{ t('storage.noRemote') }}</div></td></tr>
        </tbody>
      </table>
    </div>
  </div>

  <!-- ZFS -->
  <div v-else-if="tab === 'zfs'" class="col gap-2">
    <div v-if="!zfs.available" class="alert warn"><TriangleAlert /> {{ t('storage.zfsUnavailable') }}</div>
    <h2>{{ t('storage.zfs') }}</h2>
    <div class="card pad-0">
      <table class="tbl">
        <thead><tr><th>{{ t('storage.pool') }}</th><th>{{ t('storage.health') }}</th><th>{{ t('common.size') }}</th><th>{{ t('common.path') }}</th><th></th></tr></thead>
        <tbody>
          <tr v-for="p in zfs.pools" :key="p.name">
            <td class="bold">{{ p.name }}<div class="xs muted mono">{{ p.devices?.join(', ') }}</div></td>
            <td><span class="badge" :class="p.health === 'ONLINE' ? 'success' : 'danger'">{{ p.health }}</span></td>
            <td class="small">{{ fmtBytes(p.alloc) }} / {{ fmtBytes(p.size) }}</td>
            <td class="small mono">{{ p.mountpoint }}</td>
            <td class="actions"><button v-if="!mounts.some((m) => m.kind === 'zfs' && m.source === p.name)" class="btn sm" @click="managePool(p)"><Link /> {{ t('storage.manage') }}</button></td>
          </tr>
          <tr v-if="!zfs.pools.length"><td colspan="5" class="empty"><Database /><div>{{ t('storage.noPools') }}</div></td></tr>
        </tbody>
      </table>
    </div>
    <template v-if="zfs.importable?.length">
      <h3>{{ t('storage.importable') }}</h3>
      <div class="card pad-0"><table class="tbl"><tbody><tr v-for="p in zfs.importable" :key="p.name"><td class="bold">{{ p.name }}</td><td>{{ p.health }}</td><td class="actions"><button class="btn sm primary" @click="importPool(p.name)">{{ t('storage.import') }}</button></td></tr></tbody></table></div>
    </template>
  </div>

  <!-- dialogs -->
  <Modal v-if="mountDlg.open" :title="t('storage.mount') + ' ' + mountDlg.dev.path" size="sm" @close="mountDlg.open = false">
    <div class="field"><label>{{ t('storage.mountName') }}</label><input v-model="mountDlg.name" type="text" pattern="[a-z0-9_-]+" /><span class="hint">{{ t('storage.mountNameHint', { base: caps.mount_base }) }}</span></div>
    <label class="check"><input v-model="mountDlg.readOnly" type="checkbox" /> {{ t('storage.mountReadOnly') }}</label>
    <template #footer><button class="btn" @click="mountDlg.open = false">{{ t('common.cancel') }}</button><button class="btn primary" :disabled="mountDlg.busy || !mountDlg.name" @click="doMount">{{ t('storage.mount') }}</button></template>
  </Modal>

  <Modal v-if="fmt.open" :title="t('storage.formatTitle', { dev: fmt.dev.path })" size="sm" :no-close="fmt.busy" @close="fmt.open = false">
    <div class="alert danger"><TriangleAlert /><span>{{ t('storage.formatWarning', { dev: fmt.dev.path, size: fmtBytes(fmt.dev.size) }) }}</span></div>
    <div class="field"><label>{{ t('storage.filesystem') }}</label><select v-model="fmt.fstype"><option v-for="f in caps.filesystems" :key="f.type" :value="f.type" :disabled="!f.available">{{ f.type }}{{ f.available ? '' : ' – ' + t('storage.notAvailable') }}{{ f.note ? ' – ' + f.note : '' }}</option></select></div>
    <div class="field"><label>{{ t('storage.label') }}</label><input v-model="fmt.label" type="text" maxlength="16" /></div>
    <div class="field"><label>{{ t('common.typeToConfirm', { text: fmt.dev.name || fmt.dev.path.split('/').pop() }) }}</label><input v-model="fmt.typed" type="text" /></div>
    <div v-if="fmt.busy" class="flex"><span class="spinner" /> {{ t('storage.formatting') }}</div>
    <template #footer><button class="btn" :disabled="fmt.busy" @click="fmt.open = false">{{ t('common.cancel') }}</button><button class="btn danger" :disabled="fmt.busy || fmt.typed !== (fmt.dev.name || fmt.dev.path.split('/').pop())" @click="doFormat">{{ t('storage.format').replace('…', '') }}</button></template>
  </Modal>

  <Modal v-if="raidDlg.open" :title="t('storage.newRaid')" @close="raidDlg.open = false">
    <div class="form-grid">
      <div class="field"><label>{{ t('storage.raidName') }}</label><input v-model="raidDlg.name" type="text" pattern="[a-z0-9_-]+" /></div>
      <div class="field"><label>{{ t('storage.raidLevel') }}</label><select v-model="raidDlg.level"><option v-for="l in ['0', '1', '5', '6', '10']" :key="l" :value="l">RAID {{ l }} – {{ t('storage.raidLevelDesc.' + l) }}</option></select></div>
      <div class="field"><label>{{ t('storage.raidSpares') }}</label><input v-model="raidDlg.spares" type="number" min="0" /></div>
    </div>
    <div class="label">{{ t('storage.raidDevices') }} <span class="muted">({{ t('storage.raidMinDevices', { n: levelMin[raidDlg.level] }) }})</span></div>
    <div class="col" style="gap: 0.3rem">
      <label v-for="d in eligible" :key="d.path" class="check"><input type="checkbox" :value="d.path" v-model="raidDlg.devices" /> <Usb v-if="d.usb" width="14" height="14" /><HardDrive v-else width="14" height="14" /> {{ d.path }} – {{ d.vendor }} {{ d.model }} ({{ fmtBytes(d.size) }})</label>
      <div v-if="!eligible.length" class="muted small">{{ t('storage.noEligible') }}</div>
    </div>
    <div class="alert warn"><TriangleAlert /> {{ t('storage.raidWarning') }}</div>
    <template #footer><button class="btn" @click="raidDlg.open = false">{{ t('common.cancel') }}</button><button class="btn danger" :disabled="raidDlg.busy || raidDlg.devices.length < levelMin[raidDlg.level] + Number(raidDlg.spares)" @click="createRaid">{{ t('common.create') }}</button></template>
  </Modal>

  <Modal v-if="rem.open" :title="t('storage.newRemote')" @close="rem.open = false">
    <p class="small muted">{{ t('storage.remoteHint') }}</p>
    <div class="form-grid">
      <div class="field"><label>{{ t('storage.remoteKind') }}</label><select v-model="rem.kind"><option value="nfs">NFS</option><option value="cifs">SMB / CIFS</option></select></div>
      <div class="field"><label>{{ t('storage.server') }}</label><input v-model="rem.server" type="text" placeholder="192.168.1.20" required /></div>
      <div class="field span-2"><label>{{ rem.kind === 'nfs' ? t('storage.exportPath') : t('storage.shareName') }}</label><input v-model="rem.path" type="text" required /></div>
      <div class="field"><label>{{ t('storage.mountName') }}</label><input v-model="rem.name" type="text" :placeholder="t('common.optional')" /></div>
      <template v-if="rem.kind === 'cifs'">
        <div class="field"><label>{{ t('storage.username') }}</label><input v-model="rem.username" type="text" :placeholder="t('storage.guest')" /></div>
        <div class="field"><label>{{ t('common.password') }}</label><input v-model="rem.password" type="password" /></div>
        <div class="field"><label>{{ t('storage.domain') }}</label><input v-model="rem.domain" type="text" /></div>
      </template>
    </div>
    <label class="check"><input v-model="rem.readOnly" type="checkbox" /> {{ t('storage.mountReadOnly') }}</label>
    <template #footer><button class="btn" @click="rem.open = false">{{ t('common.cancel') }}</button><button class="btn primary" :disabled="rem.busy || !rem.server || !rem.path" @click="addRemote">{{ t('common.add') }}</button></template>
  </Modal>

  <UsbWizard v-if="wizard" @close="wizard = false" @done="load" />
  <ShareEditor v-if="shareFor" :preset-path="shareFor.mountpoint" :preset-mount="shareFor.id" :preset-name="shareFor.name" @close="shareFor = null" @saved="shareFor = null; load()" />
</template>
