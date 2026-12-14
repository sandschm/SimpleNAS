<script setup lang="ts">
import { onMounted, onUnmounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { RouterLink } from 'vue-router'
import { api } from '@/api'
import { toast, errText } from '@/composables/toast'
import { confirmDialog } from '@/composables/confirm'
import { apiErrorText } from '@/i18n'
import { plugins, type Plugin } from '@/store/plugins'
import { localize, type LocalizedText } from '@/lib/schemaForm'
import { pluginIcon } from '@/lib/pluginIcons'
import Modal from '@/components/ui/Modal.vue'
import Toggle from '@/components/ui/Toggle.vue'
import { Puzzle, RefreshCw, Settings2, FileText, RotateCw, Trash2, Download, Upload, TriangleAlert, ExternalLink, PackagePlus, ArrowUpCircle } from 'lucide-vue-next'

interface CatalogEntry {
  id: string
  name: string
  version: string
  description?: LocalizedText
  homepage?: string
  installed_version?: string
  update_available?: boolean
  installable?: boolean
  problems?: string[]
}
interface Task {
  id: string
  phase: string
  message?: string
  ok: boolean | null
  plugin_id?: string
}

const { t, te, locale } = useI18n()
const catalog = ref<{ plugins: CatalogEntry[]; error?: string | null } | null>(null)
const catalogLoading = ref(false)
const busyIds = reactive(new Set<string>())
/** Running install tasks keyed by their source: a catalog id or 'upload'. */
const tasks = reactive<Record<string, Task>>({})
const log = ref<{ open: boolean; plugin: Plugin | null; lines: string[]; loading: boolean }>({ open: false, plugin: null, lines: [], loading: false })
const upload = reactive({ file: null as File | null, sha256: '', busy: false, key: 0 })
const timers: ReturnType<typeof setTimeout>[] = []

async function load() {
  try {
    await plugins.refresh()
  } catch (e) {
    toast.error(apiErrorText(e))
  }
  if (plugins.catalogConfigured) loadCatalog()
}
async function loadCatalog() {
  catalogLoading.value = true
  try {
    catalog.value = await api.get('/plugins/catalog')
  } catch (e) {
    catalog.value = { plugins: [], error: errText(e) }
  } finally {
    catalogLoading.value = false
  }
}
onMounted(load)
onUnmounted(() => timers.forEach((x) => clearTimeout(x)))

function stateClass(s: string) {
  if (s === 'running') return 'success'
  if (s === 'starting' || s === 'restarting') return 'warn'
  if (s === 'error' || s === 'incompatible') return 'danger'
  return ''
}
function stateLabel(s: string) {
  const k = `plugins.state.${s}`
  return te(k) ? t(k) : s
}
function healthClass(h: string) {
  if (h === 'ok') return 'success'
  if (h === 'degraded') return 'warn'
  if (h === 'error') return 'danger'
  return ''
}
function healthDot(h: string) {
  if (h === 'ok') return 'on'
  if (h === 'degraded') return 'warn'
  if (h === 'error') return 'off'
  return ''
}
function healthLabel(h: string) {
  const k = `plugins.health.${h}`
  return te(k) ? t(k) : h
}
function desc(x: { description?: LocalizedText }) {
  return localize(x.description, locale.value)
}
function hasPage(p: Plugin) {
  return (p.ui?.mode && p.ui.mode !== 'none') || p.has_settings || (p.jobs?.length || 0) > 0
}

async function lifecycle(p: Plugin, action: 'enable' | 'disable' | 'restart') {
  busyIds.add(p.id)
  try {
    const r = await api.post<{ plugin?: Plugin }>(`/plugins/${encodeURIComponent(p.id)}/${action}`)
    if (r?.plugin) plugins.upsert(r.plugin)
    toast.success(t(action === 'enable' ? 'plugins.enabled' : action === 'disable' ? 'plugins.disabled' : 'plugins.restarted', { name: p.name }))
    // The state settles asynchronously (starting → running); refresh once more shortly after.
    timers.push(setTimeout(() => plugins.refresh().catch(() => {}), 1500))
  } catch (e) {
    toast.error(apiErrorText(e))
  } finally {
    busyIds.delete(p.id)
  }
}
async function showLog(p: Plugin) {
  log.value = { open: true, plugin: p, lines: [], loading: true }
  await refreshLog()
}
async function refreshLog() {
  const p = log.value.plugin
  if (!p) return
  log.value.loading = true
  try {
    const r = await api.get<{ lines?: string[] }>(`/plugins/${encodeURIComponent(p.id)}/log?tail=200`)
    log.value.lines = r?.lines || []
  } catch (e) {
    toast.error(apiErrorText(e))
  } finally {
    log.value.loading = false
  }
}
async function remove(p: Plugin) {
  const r = await confirmDialog({
    title: t('plugins.remove'), message: t('plugins.removeConfirm', { name: p.name }), danger: true,
    confirmText: t('common.remove'), checkbox: t('plugins.purge'),
  })
  if (!r.ok) return
  busyIds.add(p.id)
  try {
    await api.del(`/plugins/${encodeURIComponent(p.id)}?purge=${r.checked ? 'true' : 'false'}`)
    plugins.remove(p.id)
    toast.success(t('plugins.removed', { name: p.name }))
    await load()
  } catch (e) {
    toast.error(apiErrorText(e))
  } finally {
    busyIds.delete(p.id)
  }
}

// ---- install tasks
function track(source: string, taskId: string) {
  tasks[source] = { id: taskId, phase: 'downloading', message: '', ok: null }
  poll(source)
}
async function poll(source: string) {
  const current = tasks[source]
  if (!current) return
  try {
    const r = await api.get<Task>(`/plugins/tasks/${encodeURIComponent(current.id)}`)
    tasks[source] = { ...current, ...r }
    if (r.ok === null || r.ok === undefined) {
      timers.push(setTimeout(() => poll(source), 1000))
      return
    }
    if (r.ok) {
      toast.success(t('plugins.taskDone', { id: r.plugin_id || source }))
      if (source === 'upload') {
        upload.file = null
        upload.sha256 = ''
        upload.key++
      }
    } else {
      toast.error(t('plugins.taskFailed', { msg: r.message || '' }))
    }
    timers.push(setTimeout(() => delete tasks[source], r.ok ? 4000 : 12000))
    await load()
  } catch (e) {
    tasks[source] = { ...current, phase: 'failed', ok: false, message: errText(e) }
    toast.error(apiErrorText(e))
    timers.push(setTimeout(() => delete tasks[source], 12000))
  }
}
function taskLabel(tsk: Task) {
  const k = `plugins.task.${tsk.phase}`
  return te(k) ? t(k) : tsk.phase
}
async function startInstall(entry: CatalogEntry) {
  try {
    const r = await api.post<{ task: string }>('/plugins/install', { id: entry.id })
    track(entry.id, r.task)
  } catch (e) {
    toast.error(apiErrorText(e))
  }
}
async function doUpload() {
  if (!upload.file) return
  upload.busy = true
  const fd = new FormData()
  fd.append('package', upload.file)
  if (upload.sha256.trim()) fd.append('sha256', upload.sha256.trim())
  try {
    const r = await api.post<{ task: string }>('/plugins/upload', fd)
    track('upload', r.task)
  } catch (e) {
    toast.error(apiErrorText(e))
  } finally {
    upload.busy = false
  }
}
</script>

<template>
  <div class="flex between flex-wrap">
    <div class="muted small">
      {{ t('plugins.count', { n: plugins.items.length }) }}<template v-if="plugins.protocol"> · {{ t('plugins.protocol', { n: plugins.protocol }) }}</template>
    </div>
    <button class="btn" :disabled="plugins.loading" @click="load"><RefreshCw /> {{ t('common.refresh') }}</button>
  </div>

  <div class="grid grid-2">
    <div v-for="p in plugins.items" :key="p.id" class="card">
      <div class="card-head">
        <h2><component :is="pluginIcon(p.nav?.icon)" /> {{ p.name }} <span class="badge">{{ p.version }}</span></h2>
        <Toggle :model-value="p.enabled" :disabled="busyIds.has(p.id) || p.state === 'incompatible'" @update:model-value="lifecycle(p, $event ? 'enable' : 'disable')" />
      </div>
      <div class="chip-list">
        <span class="badge" :class="stateClass(p.state)"><span class="dot" :class="p.state === 'running' ? 'on' : p.state === 'error' || p.state === 'incompatible' ? 'off' : p.enabled ? 'warn' : ''" /> {{ stateLabel(p.state) }}</span>
        <span v-if="p.health && p.enabled" class="badge" :class="healthClass(p.health.status)"><span class="dot" :class="healthDot(p.health.status)" /> {{ healthLabel(p.health.status) }}</span>
        <span v-if="p.update_available" class="badge accent"><ArrowUpCircle /> {{ t('plugins.updateAvailable', { v: p.update_available }) }}</span>
        <span v-if="p.ui?.users" class="badge">{{ t('plugins.usersVisible') }}</span>
        <span v-if="p.ui?.mode === 'iframe'" class="badge">{{ t('plugins.iframe') }}</span>
      </div>
      <p v-if="desc(p)" class="small muted mt-1">{{ desc(p) }}</p>
      <div v-if="p.health?.message && p.enabled" class="small mt-1" :class="{ 'danger-text': p.health.status === 'error', 'warn-text': p.health.status === 'degraded' }">{{ p.health.message }}</div>
      <div v-if="p.error" class="alert danger small mt-1"><TriangleAlert /><span>{{ p.error }}</span></div>
      <div v-if="p.requirements && !p.requirements.ok" class="alert warn small mt-1">
        <TriangleAlert />
        <div><div class="bold">{{ t('plugins.requirements') }}</div><div v-for="(pr, i) in p.requirements.problems || []" :key="i">{{ pr }}</div></div>
      </div>
      <div class="btn-row mt-2">
        <RouterLink v-if="hasPage(p)" class="btn sm" :to="`/plugins/${encodeURIComponent(p.id)}`">
          <Settings2 /> {{ p.ui?.mode === 'iframe' ? t('plugins.open') : t('plugins.settings') }}
        </RouterLink>
        <button class="btn sm" @click="showLog(p)"><FileText /> {{ t('plugins.log') }}</button>
        <button v-if="p.enabled" class="btn sm" :disabled="busyIds.has(p.id)" @click="lifecycle(p, 'restart')"><RotateCw /> {{ t('plugins.restart') }}</button>
        <a v-if="p.homepage" class="btn sm ghost" :href="p.homepage" target="_blank" rel="noopener"><ExternalLink /> {{ t('plugins.homepage') }}</a>
        <span class="grow" />
        <button class="btn sm ghost danger-text" :disabled="busyIds.has(p.id)" @click="remove(p)"><Trash2 /> {{ t('plugins.remove') }}</button>
      </div>
    </div>
    <div v-if="plugins.loaded && !plugins.items.length" class="card empty" style="grid-column: 1 / -1"><Puzzle /><div>{{ t('plugins.none') }}</div></div>
  </div>

  <div class="card pad-0">
    <div class="flex between" style="padding: 0.8rem 1rem">
      <div>
        <h2 class="flex"><PackagePlus width="18" height="18" style="color: var(--accent)" /> {{ t('plugins.catalog') }}</h2>
        <div class="xs muted">{{ t('plugins.catalogHint') }}</div>
      </div>
      <button v-if="plugins.catalogConfigured" class="btn sm ghost" :disabled="catalogLoading" @click="loadCatalog"><RefreshCw /></button>
    </div>
    <div v-if="!plugins.catalogConfigured" class="alert info small" style="margin: 0 1rem 1rem">{{ t('plugins.noCatalog') }}</div>
    <template v-else>
      <div v-if="catalog?.error" class="alert warn small" style="margin: 0 1rem 1rem"><TriangleAlert /><span>{{ t('plugins.catalogError', { msg: catalog.error }) }}</span></div>
      <table v-if="catalog?.plugins?.length" class="tbl">
        <thead><tr><th>{{ t('common.name') }}</th><th>{{ t('common.description') }}</th><th>{{ t('common.version') }}</th><th></th></tr></thead>
        <tbody>
          <tr v-for="c in catalog.plugins" :key="c.id">
            <td><div class="bold">{{ c.name }}</div><div class="xs muted mono">{{ c.id }}</div></td>
            <td class="small muted">
              {{ desc(c) }}
              <a v-if="c.homepage" :href="c.homepage" target="_blank" rel="noopener" :title="t('plugins.homepage')"><ExternalLink width="12" height="12" /></a>
            </td>
            <td class="small">
              <span class="mono">{{ c.version }}</span>
              <div v-if="c.installed_version" class="xs muted">{{ t('plugins.isInstalled') }}: {{ c.installed_version }}</div>
            </td>
            <td class="actions">
              <div v-if="tasks[c.id]" class="flex small" style="justify-content: flex-end">
                <span v-if="tasks[c.id]!.ok === null || tasks[c.id]!.ok === undefined" class="spinner" />
                <span :class="{ 'danger-text': tasks[c.id]!.ok === false, 'success-text': tasks[c.id]!.ok === true }">{{ taskLabel(tasks[c.id]!) }}</span>
                <span v-if="tasks[c.id]!.message" class="muted xs">{{ tasks[c.id]!.message }}</span>
              </div>
              <template v-else>
                <button v-if="c.installed_version && c.update_available" class="btn sm primary" :disabled="c.installable === false" @click="startInstall(c)"><Download /> {{ t('plugins.update') }}</button>
                <span v-else-if="c.installed_version" class="badge success">{{ t('plugins.isInstalled') }}</span>
                <button v-else class="btn sm primary" :disabled="c.installable === false" :title="c.problems?.join('\n')" @click="startInstall(c)"><Download /> {{ t('plugins.install') }}</button>
                <div v-if="c.installable === false && c.problems?.length" class="xs warn-text" style="white-space: normal; max-width: 260px; margin-left: auto; margin-top: 0.3rem">{{ c.problems.join(' · ') }}</div>
              </template>
            </td>
          </tr>
        </tbody>
      </table>
      <div v-else-if="catalogLoading" class="empty small">{{ t('common.loading') }}</div>
      <div v-else-if="catalog && !catalog.error" class="empty small">{{ t('plugins.catalogEmpty') }}</div>
    </template>
  </div>

  <div class="card">
    <div class="card-head"><h2><Upload /> {{ t('plugins.upload') }}</h2></div>
    <p class="small muted">{{ t('plugins.uploadHint') }}</p>
    <div class="form-grid mt-1">
      <div class="field"><label>{{ t('plugins.packageFile') }}</label><input :key="upload.key" type="file" accept=".tar.gz,.tgz,application/gzip,application/x-gzip" @change="(e: any) => (upload.file = e.target.files[0] || null)" /></div>
      <div class="field"><label>{{ t('plugins.sha256') }}</label><input v-model="upload.sha256" type="text" class="mono" maxlength="64" spellcheck="false" /></div>
    </div>
    <div class="btn-row mt-2">
      <button class="btn primary" :disabled="!upload.file || upload.busy || !!tasks.upload" @click="doUpload"><Upload /> {{ t('common.upload') }}</button>
      <div v-if="tasks.upload" class="flex small">
        <span v-if="tasks.upload.ok === null || tasks.upload.ok === undefined" class="spinner" />
        <span :class="{ 'danger-text': tasks.upload.ok === false, 'success-text': tasks.upload.ok === true }">{{ taskLabel(tasks.upload) }}</span>
        <span v-if="tasks.upload.message" class="muted xs">{{ tasks.upload.message }}</span>
      </div>
    </div>
  </div>

  <Modal v-if="log.open" :title="t('plugins.logOf', { name: log.plugin?.name || '' })" size="lg" @close="log.open = false">
    <div class="flex between">
      <span class="small muted">{{ log.lines.length }} · tail 200</span>
      <button class="btn sm" :disabled="log.loading" @click="refreshLog"><RefreshCw /> {{ t('common.refresh') }}</button>
    </div>
    <pre v-if="log.lines.length">{{ log.lines.join('\n') }}</pre>
    <div v-else class="empty small">{{ log.loading ? t('common.loading') : t('plugins.logEmpty') }}</div>
  </Modal>
</template>
