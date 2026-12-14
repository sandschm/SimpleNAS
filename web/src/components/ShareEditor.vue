<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { api } from '@/api'
import { toast } from '@/composables/toast'
import { apiErrorText } from '@/i18n'
import Modal from '@/components/ui/Modal.vue'
import ToggleRow from '@/components/ui/ToggleRow.vue'
import PathPicker from '@/components/ui/PathPicker.vue'
import SchemaForm from '@/components/SchemaForm.vue'
import { plugins } from '@/store/plugins'
import { defaults, prepareForSave, validate, type Values } from '@/lib/schemaForm'
import { pluginIcon } from '@/lib/pluginIcons'
import { Plus, Trash2, FolderSearch, TriangleAlert } from 'lucide-vue-next'

const props = defineProps<{ share?: any; presetPath?: string; presetMount?: string; presetName?: string }>()
const emit = defineEmits<{ close: []; saved: [share: any] }>()
const { t } = useI18n()

const users = ref<any[]>([])
const groups = ref<any[]>([])
const mounts = ref<any[]>([])
const picker = ref(false)
const busy = ref(false)

const form = reactive({
  name: props.share?.name || props.presetName || '',
  path: props.share?.path || props.presetPath || '',
  comment: props.share?.comment || '',
  enabled: props.share ? props.share.enabled : true,
  browseable: props.share ? props.share.browseable : true,
  guest: props.share?.guest_ok ? props.share.guest_access || 'ro' : 'none',
  acl: (props.share?.acl ? JSON.parse(JSON.stringify(props.share.acl)) : [{ subject: 'group:nas-users', access: 'rw' }]) as { subject: string; access: string }[],
  smb: props.share ? props.share.smb : true,
  nfs: props.share?.nfs || false,
  nfs_clients: (props.share?.nfs_clients ? JSON.parse(JSON.stringify(props.share.nfs_clients)) : []) as { host: string; access: string }[],
  time_machine: props.share?.time_machine || false,
  time_machine_max_gb: props.share?.time_machine_max_gb || 0,
  recycle_bin: props.share?.recycle_bin || false,
  mount_id: props.share?.mount_id || props.presetMount || '',
  create_dir: true,
  apply_acl_recursive: false,
  // Per-plugin share options: { pluginId: { optionKey: value } }. Keys of plugins that are not enabled right now are kept as they are.
  plugins: (props.share?.plugins ? JSON.parse(JSON.stringify(props.share.plugins)) : {}) as Record<string, Values>,
})
const showPluginErrors = ref(false)

// Enabled plugins that declare share options get their own section in the editor.
const pluginSections = computed(() => plugins.withShareOptions)
watch(pluginSections, (secs) => {
  for (const p of secs) form.plugins[p.id] = { ...defaults(p.share_options || []), ...(form.plugins[p.id] || {}) }
}, { immediate: true })

onMounted(async () => {
  plugins.load().catch(() => { /* no plugin section then */ })
  try {
    ;[users.value, groups.value, mounts.value] = await Promise.all([api.get('/users'), api.get('/groups'), api.get('/storage/mounts')])
  } catch (e) {
    toast.error(apiErrorText(e))
  }
})
const subjects = computed(() => [
  ...groups.value.map((g) => ({ id: 'group:' + g.name, label: `${t('common.group')}: ${g.name}` })),
  ...users.value.map((u) => ({ id: 'user:' + u.username, label: `${t('common.user')}: ${u.username}` })),
])
const pathMount = computed(() => mounts.value.find((m) => form.path === m.mountpoint || form.path.startsWith(m.mountpoint + '/')))
const fsNoAcl = computed(() => {
  const m = pathMount.value
  return m && !m.posix_acl ? m.fstype : props.share && props.share.fstype && !props.share.posix_acl ? props.share.fstype : ''
})
function addAcl() {
  const used = new Set(form.acl.map((a) => a.subject))
  const free = subjects.value.find((s) => !used.has(s.id))
  form.acl.push({ subject: free?.id || '', access: 'rw' })
}
async function save() {
  // Validate the option blocks of enabled plugins; blocks of disabled plugins pass through untouched.
  const pluginsBody: Record<string, Values> = { ...form.plugins }
  let invalid = false
  for (const p of pluginSections.value) {
    const fields = p.share_options || []
    if (Object.keys(validate(fields, form.plugins[p.id] || {})).length) invalid = true
    pluginsBody[p.id] = prepareForSave(fields, form.plugins[p.id] || {})
  }
  if (invalid) {
    showPluginErrors.value = true
    toast.error(t('plugins.fixErrors'))
    return
  }
  busy.value = true
  try {
    const body = {
      name: form.name, path: form.path, comment: form.comment, enabled: form.enabled, browseable: form.browseable,
      guest_ok: form.guest !== 'none', guest_access: form.guest === 'none' ? 'ro' : form.guest,
      acl: form.acl.filter((a) => a.subject), smb: form.smb, nfs: form.nfs, nfs_clients: form.nfs_clients.filter((c) => c.host),
      time_machine: form.time_machine, time_machine_max_gb: Number(form.time_machine_max_gb) || 0, recycle_bin: form.recycle_bin,
      mount_id: form.mount_id, create_dir: form.create_dir, apply_acl_recursive: form.apply_acl_recursive,
      plugins: pluginsBody,
    }
    const r = props.share ? await api.put(`/shares/${props.share.id}`, body) : await api.post('/shares', body)
    if (r.warning) toast.warning(t('shares.warning', { msg: r.warning }))
    else toast.success(props.share ? t('shares.updated', { name: form.name }) : t('shares.created', { name: form.name }))
    emit('saved', r.share)
  } catch (e) {
    toast.error(apiErrorText(e))
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <Modal :title="share ? t('shares.editShare') : t('shares.newShare')" size="lg" @close="emit('close')">
    <form id="shareform" class="col gap-2" @submit.prevent="save">
      <div class="form-grid">
        <div class="field"><label>{{ t('shares.name') }}</label><input v-model="form.name" type="text" required maxlength="40" /></div>
        <div class="field"><label>{{ t('shares.comment') }}</label><input v-model="form.comment" type="text" /></div>
        <div class="field span-2">
          <label>{{ t('shares.path') }}</label>
          <div class="flex"><input v-model="form.path" type="text" required class="grow mono" placeholder="/media/simplenas/…" /><button type="button" class="btn" @click="picker = true"><FolderSearch /> {{ t('shares.browse') }}</button></div>
          <label class="check mt-1"><input v-model="form.create_dir" type="checkbox" /> {{ t('shares.createDir') }}</label>
          <div v-if="pathMount" class="hint">{{ t('shares.onMount') }}: {{ pathMount.name }} ({{ pathMount.fstype }})</div>
        </div>
      </div>
      <div v-if="fsNoAcl" class="alert warn"><TriangleAlert /><span>{{ t('shares.noPosixAcl', { fs: fsNoAcl }) }}</span></div>

      <div>
        <div class="flex between mb-1"><div class="label">{{ t('shares.acl') }}</div><button type="button" class="btn sm" @click="addAcl"><Plus /> {{ t('shares.addEntry') }}</button></div>
        <div class="hint mb-1">{{ t('shares.aclHint') }}</div>
        <div v-for="(a, i) in form.acl" :key="i" class="flex mb-1">
          <select v-model="a.subject" class="grow"><option value="">{{ t('common.select') }}</option><option v-for="s in subjects" :key="s.id" :value="s.id">{{ s.label }}</option></select>
          <select v-model="a.access" style="width: 160px"><option value="ro">{{ t('common.readOnly') }}</option><option value="rw">{{ t('common.readWrite') }}</option></select>
          <button type="button" class="btn icon ghost danger-text" @click="form.acl.splice(i, 1)"><Trash2 /></button>
        </div>
        <div v-if="!form.acl.length" class="alert info small">{{ t('shares.noAcl') }}</div>
        <div class="field mt-1"><label>{{ t('shares.guest') }}</label>
          <select v-model="form.guest"><option value="none">{{ t('shares.guestNone') }}</option><option value="ro">{{ t('shares.guestRO') }}</option><option value="rw">{{ t('shares.guestRW') }}</option></select></div>
        <label v-if="share" class="check mt-1"><input v-model="form.apply_acl_recursive" type="checkbox" /> {{ t('shares.applyRecursive') }}</label>
      </div>

      <div>
        <div class="label mb-1">{{ t('shares.protocols') }}</div>
        <ToggleRow v-model="form.smb" :title="t('shares.smb')" />
        <ToggleRow v-model="form.nfs" :title="t('shares.nfs')" />
        <div v-if="form.nfs" class="card" style="padding: 0.8rem; margin: 0.4rem 0">
          <div class="flex between mb-1"><span class="label">{{ t('shares.nfsClients') }}</span><button type="button" class="btn sm" @click="form.nfs_clients.push({ host: '', access: 'rw' })"><Plus /></button></div>
          <div v-for="(c, i) in form.nfs_clients" :key="i" class="flex mb-1">
            <input v-model="c.host" type="text" class="grow mono" :placeholder="t('shares.nfsHost')" />
            <select v-model="c.access" style="width: 160px"><option value="ro">{{ t('common.readOnly') }}</option><option value="rw">{{ t('common.readWrite') }}</option></select>
            <button type="button" class="btn icon ghost danger-text" @click="form.nfs_clients.splice(i, 1)"><Trash2 /></button>
          </div>
          <div v-if="!form.nfs_clients.length" class="hint">{{ t('settings.defaultClientsHint') }}</div>
        </div>
        <ToggleRow v-model="form.time_machine" :title="t('shares.timeMachine')" />
        <div v-if="form.time_machine" class="field" style="max-width: 260px; margin: 0.4rem 0"><label>{{ t('shares.tmMax') }}</label><input v-model="form.time_machine_max_gb" type="number" min="0" /></div>
        <ToggleRow v-model="form.recycle_bin" :title="t('shares.recycle')" :desc="t('shares.recycleHint')" />
        <ToggleRow v-model="form.browseable" :title="t('shares.browseable')" />
        <ToggleRow v-model="form.enabled" :title="t('shares.enabled')" />
      </div>

      <div v-if="pluginSections.length">
        <div class="label mb-1">{{ t('plugins.shareOptions') }}</div>
        <div class="hint mb-1">{{ t('plugins.shareOptionsHint') }}</div>
        <div v-for="p in pluginSections" :key="p.id" class="card" style="padding: 0.8rem; margin: 0.4rem 0">
          <div class="flex mb-1"><component :is="pluginIcon(p.nav?.icon)" width="16" height="16" style="color: var(--accent)" /><span class="bold">{{ p.name }}</span> <span class="badge">{{ p.version }}</span></div>
          <SchemaForm v-if="form.plugins[p.id]" v-model="form.plugins[p.id]" :fields="p.share_options || []" :show-all-errors="showPluginErrors" />
        </div>
      </div>
    </form>
    <template #footer>
      <button class="btn" type="button" @click="emit('close')">{{ t('common.cancel') }}</button>
      <button class="btn primary" type="submit" form="shareform" :disabled="busy">{{ t('common.save') }}</button>
    </template>
    <PathPicker v-if="picker" :start="form.path || undefined" :mounts="mounts" @close="picker = false" @pick="(p) => { form.path = p; picker = false }" />
  </Modal>
</template>
