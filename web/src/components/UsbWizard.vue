<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { api } from '@/api'
import { toast } from '@/composables/toast'
import { apiErrorText } from '@/i18n'
import { fmtBytes, copyText } from '@/utils'
import Modal from '@/components/ui/Modal.vue'
import { Usb, RefreshCw, Check, Copy, TriangleAlert } from 'lucide-vue-next'

const emit = defineEmits<{ close: []; done: [] }>()
const { t } = useI18n()
const step = ref(1)
const devices = ref<any[]>([])
const filesystems = ref<any[]>([])
const groups = ref<any[]>([])
const users = ref<any[]>([])
const mountBase = ref('/media/simplenas')
const busy = ref(false)
const progress = ref('')
const error = ref('')
const result = ref<any>(null)

const sel = reactive({
  disk: null as any,
  mode: 'existing' as 'existing' | 'format',
  partition: '' as string,
  fstype: 'ext4',
  label: '',
  mountName: '',
  shareName: '',
  acl: [{ subject: 'group:nas-users', access: 'rw' }] as { subject: string; access: string }[],
  guest: 'none',
  nfs: false,
  readOnly: false,
})

async function load() {
  try {
    const [d, f, g, u] = await Promise.all([api.get('/storage/devices'), api.get('/storage/filesystems'), api.get('/groups'), api.get('/users')])
    devices.value = d.filter((x: any) => x.usb && x.type === 'disk' && !x.system)
    filesystems.value = f.filesystems.filter((x: any) => x.available)
    mountBase.value = f.mount_base
    groups.value = g
    users.value = u
  } catch (e) {
    toast.error(apiErrorText(e))
  }
}
onMounted(load)

const partitions = computed(() => {
  if (!sel.disk) return []
  const list: any[] = []
  const walk = (d: any) => { if (d.fstype && !d.raid_member && !d.zfs_member) list.push(d); d.children?.forEach(walk) }
  walk(sel.disk)
  return list
})
const subjects = computed(() => [
  ...groups.value.map((g) => ({ id: 'group:' + g.name, label: `${t('common.group')}: ${g.name}` })),
  ...users.value.map((u) => ({ id: 'user:' + u.username, label: `${t('common.user')}: ${u.username}` })),
])
function pickDisk(d: any) {
  sel.disk = d
  sel.mode = partitions.value.length ? 'existing' : 'format'
  sel.partition = partitions.value[0]?.path || ''
  const base = (partitions.value[0]?.label || d.model || d.name || 'usb').toString()
  sel.label = base.replace(/[^A-Za-z0-9_-]/g, '').slice(0, 16) || 'usb'
  sel.mountName = base.toLowerCase().replace(/[^a-z0-9_-]+/g, '-').replace(/^-|-$/g, '') || 'usb'
  sel.shareName = sel.mountName
}
const canNext = computed(() => {
  if (step.value === 1) return !!sel.disk && (sel.mode === 'format' ? !!sel.fstype : !!sel.partition)
  if (step.value === 2) return !!sel.mountName
  if (step.value === 3) return !!sel.shareName
  return true
})
const inUse = computed(() => sel.disk && partitions.value.some((p) => p.mountpoints?.length))

async function run() {
  busy.value = true
  error.value = ''
  step.value = 4
  try {
    let device = sel.partition
    if (sel.mode === 'format') {
      progress.value = t('storage.formatting')
      const r = await api.post('/storage/format', { device: sel.disk.path, fstype: sel.fstype, label: sel.label, name: sel.mountName })
      device = r.device
      if (sel.fstype === 'zfs') {
        progress.value = t('storage.mount')
        const m = await api.post('/storage/mounts', { kind: 'zfs', pool: r.pool, name: sel.mountName })
        await createShare(m)
        return
      }
    }
    progress.value = t('storage.mount')
    const m = await api.post('/storage/mounts', { kind: 'disk', device, name: sel.mountName, read_only: sel.readOnly })
    await createShare(m)
  } catch (e) {
    error.value = apiErrorText(e)
  } finally {
    busy.value = false
  }
}
async function createShare(m: any) {
  progress.value = t('shares.newShare')
  const r = await api.post('/shares', {
    name: sel.shareName, path: m.mountpoint, enabled: true, browseable: true, guest_ok: sel.guest !== 'none', guest_access: sel.guest === 'none' ? 'ro' : sel.guest,
    acl: sel.acl.filter((a) => a.subject), smb: true, nfs: sel.nfs, nfs_clients: [], mount_id: m.id, create_dir: false,
  })
  result.value = { mount: m, share: r.share, warning: r.warning }
  progress.value = ''
  emit('done')
}
async function copy(s: string) { await copyText(s); toast.info(t('common.copied')) }
</script>

<template>
  <Modal :title="t('storage.wizard')" size="lg" :no-close="busy" @close="emit('close')">
    <div class="steps">
      <div v-for="(s, i) in [t('storage.wizStep1'), t('storage.wizStep2'), t('storage.wizStep3'), t('storage.wizStep4')]" :key="i" class="step" :class="{ active: step === i + 1, done: step > i + 1 }"><span class="n">{{ i + 1 }}</span>{{ s }}</div>
    </div>

    <template v-if="step === 1">
      <div class="flex between"><span class="label">{{ t('storage.disks') }} ({{ t('storage.usb') }})</span><button class="btn sm" @click="load"><RefreshCw /> {{ t('common.refresh') }}</button></div>
      <div v-if="!devices.length" class="empty"><Usb /><div>{{ t('storage.wizNoUsb') }}</div></div>
      <div class="col">
        <div v-for="d in devices" :key="d.path" class="card" style="padding: 0.8rem; cursor: pointer" :style="sel.disk?.path === d.path ? 'border-color: var(--accent); box-shadow: 0 0 0 3px var(--accent-soft)' : ''" @click="pickDisk(d)">
          <div class="flex between">
            <div class="flex"><Usb width="18" height="18" style="color: var(--accent)" /><span class="bold">{{ d.vendor }} {{ d.model || d.name }}</span><code>{{ d.path }}</code></div>
            <span class="muted small">{{ fmtBytes(d.size) }}</span>
          </div>
          <div class="chip-list mt-1">
            <span v-for="p in (d.children?.length ? d.children : [d]).filter((x: any) => x.fstype)" :key="p.path" class="badge">{{ p.name }} · {{ p.fstype }}<template v-if="p.label"> · {{ p.label }}</template><template v-if="p.mountpoints?.length"> · {{ p.mountpoints[0] }}</template></span>
            <span v-if="!(d.children?.length ? d.children : [d]).some((x: any) => x.fstype)" class="badge warn">{{ t('storage.noFs') }}</span>
          </div>
        </div>
      </div>
      <div v-if="sel.disk" class="card" style="padding: 0.9rem">
        <div v-if="inUse" class="alert warn mb-1"><TriangleAlert /><span>{{ t('storage.mounted') }} – {{ partitions.filter((p) => p.mountpoints?.length).map((p) => p.mountpoints[0]).join(', ') }}</span></div>
        <label class="check mb-1"><input v-model="sel.mode" type="radio" value="existing" :disabled="!partitions.length" /> {{ t('storage.wizUseExisting') }}</label>
        <div v-if="sel.mode === 'existing'" class="field" style="margin-left: 1.6rem"><label>{{ t('storage.wizPickPartition') }}</label>
          <select v-model="sel.partition"><option v-for="p in partitions" :key="p.path" :value="p.path">{{ p.path }} – {{ p.fstype }} {{ p.label }} ({{ fmtBytes(p.size) }})</option></select>
          <label class="check mt-1"><input v-model="sel.readOnly" type="checkbox" /> {{ t('storage.mountReadOnly') }}</label></div>
        <label class="check mt-1 mb-1"><input v-model="sel.mode" type="radio" value="format" /> <span class="danger-text">{{ t('storage.wizFormat') }}</span></label>
        <div v-if="sel.mode === 'format'" class="form-grid" style="margin-left: 1.6rem">
          <div class="field"><label>{{ t('storage.filesystem') }}</label><select v-model="sel.fstype"><option v-for="f in filesystems" :key="f.type" :value="f.type">{{ f.type }}{{ f.note ? ' – ' + f.note : '' }}</option></select></div>
          <div class="field"><label>{{ t('storage.label') }}</label><input v-model="sel.label" type="text" maxlength="16" /></div>
        </div>
      </div>
    </template>

    <template v-else-if="step === 2">
      <div class="field"><label>{{ t('storage.mountName') }}</label><input v-model="sel.mountName" type="text" pattern="[a-z0-9_-]+" required /><span class="hint">{{ t('storage.wizMountHint') }} <code>{{ mountBase }}/{{ sel.mountName }}</code></span></div>
    </template>

    <template v-else-if="step === 3">
      <div class="field"><label>{{ t('storage.wizShareName') }}</label><input v-model="sel.shareName" type="text" required maxlength="40" /></div>
      <div class="flex between mb-1"><div class="label">{{ t('shares.acl') }}</div><button type="button" class="btn sm" @click="sel.acl.push({ subject: '', access: 'rw' })">+ {{ t('shares.addEntry') }}</button></div>
      <div v-for="(a, i) in sel.acl" :key="i" class="flex mb-1">
        <select v-model="a.subject" class="grow"><option value="">{{ t('common.select') }}</option><option v-for="s in subjects" :key="s.id" :value="s.id">{{ s.label }}</option></select>
        <select v-model="a.access" style="width: 160px"><option value="ro">{{ t('common.readOnly') }}</option><option value="rw">{{ t('common.readWrite') }}</option></select>
        <button type="button" class="btn ghost sm" @click="sel.acl.splice(i, 1)">×</button>
      </div>
      <div class="field"><label>{{ t('shares.guest') }}</label><select v-model="sel.guest"><option value="none">{{ t('shares.guestNone') }}</option><option value="ro">{{ t('shares.guestRO') }}</option><option value="rw">{{ t('shares.guestRW') }}</option></select></div>
      <label class="check"><input v-model="sel.nfs" type="checkbox" /> {{ t('shares.nfs') }}</label>
    </template>

    <template v-else>
      <div v-if="busy" class="flex"><span class="spinner" /> {{ t('storage.wizRunning') }} {{ progress }}</div>
      <div v-else-if="error" class="alert danger"><TriangleAlert /><span>{{ t('storage.wizErr', { msg: error }) }}</span></div>
      <template v-else-if="result">
        <div class="alert success"><Check /><span>{{ t('storage.wizDone') }}</span></div>
        <div v-if="result.warning" class="alert warn"><TriangleAlert /><span>{{ result.warning }}</span></div>
        <div class="small">
          <div class="flex"><code class="grow">{{ result.share.connect.unc_path }}</code><button class="btn sm icon ghost" @click="copy(result.share.connect.unc_path)"><Copy /></button></div>
          <div class="flex"><code class="grow">{{ result.share.connect.smb_url }}</code><button class="btn sm icon ghost" @click="copy(result.share.connect.smb_url)"><Copy /></button></div>
          <div v-if="result.share.connect.nfs_path" class="flex"><code class="grow">{{ result.share.connect.nfs_path }}</code><button class="btn sm icon ghost" @click="copy(result.share.connect.nfs_path)"><Copy /></button></div>
        </div>
        <p class="small muted">{{ t('storage.wizStop') }}</p>
      </template>
    </template>

    <template #footer>
      <button v-if="step > 1 && step < 4" class="btn" @click="step--">{{ t('common.back') }}</button>
      <button v-if="step < 3" class="btn primary" :disabled="!canNext" @click="step++">{{ t('common.next') }}</button>
      <button v-else-if="step === 3" class="btn" :class="sel.mode === 'format' ? 'danger' : 'primary'" :disabled="!canNext" @click="run">{{ sel.mode === 'format' ? t('storage.format').replace('…', '') + ' & ' + t('common.finish') : t('common.finish') }}</button>
      <button v-else class="btn primary" :disabled="busy" @click="emit('close')">{{ t('common.close') }}</button>
    </template>
  </Modal>
</template>
