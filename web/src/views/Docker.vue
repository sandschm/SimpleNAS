<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { api } from '@/api'
import { toast } from '@/composables/toast'
import { confirmDialog } from '@/composables/confirm'
import { apiErrorText, currentLocale } from '@/i18n'
import { fmtBytes, fmtDate } from '@/utils'
import {
  composeScheduleFor, composeScheduleSpec, cronForPreset, cronLooksValid, CRON_PRESETS, DEFAULT_CRON, presetFor, runState, type CronPreset, type Schedule,
} from '@/lib/schedules'
import Modal from '@/components/ui/Modal.vue'
import ToggleRow from '@/components/ui/ToggleRow.vue'
import {
  Container, Play, Square, RotateCw, FileText, RefreshCw, TriangleAlert, Layers, CloudDownload, CalendarClock, Trash2, CircleCheck, CircleX, Images, Pencil, Plus, Upload,
} from 'lucide-vue-next'

interface DockerImage {
  id: string; short_id: string; tags: string[]; repos: string[]; size: number; created: number; in_use: boolean; containers: string[]
}

const { t } = useI18n()
const info = ref<any>(null)
const data = ref<any>({ available: true, projects: [] })
const schedules = ref<Schedule[]>([])
const logs = ref<{ open: boolean; name: string; text: string }>({ open: false, name: '', text: '' })
const settings = ref<any>(null)
/** Project names with an update in progress (the button shows a spinner). */
const updating = reactive(new Set<string>())
const result = ref<{ open: boolean; title: string; okText: string; ok: boolean; log: string; error: string }>({ open: false, title: '', okText: '', ok: true, log: '', error: '' })
/** Shows the log of a finished compose action. */
function showResult(title: string, okText: string, ok: boolean, log: string, error = '') {
  result.value = { open: true, title, okText, ok, log, error }
}
const sched = reactive({
  open: false, project: '', existing: null as Schedule | null, preset: 'daily' as CronPreset, cron: DEFAULT_CRON, prune: false, enabled: true, busy: false, touched: false,
})
let timer: any

async function load() {
  try {
    ;[info.value, data.value] = await Promise.all([api.get('/docker/info'), api.get('/docker/containers')])
  } catch (e) { toast.error(apiErrorText(e)) }
  try {
    schedules.value = (await api.get<{ schedules: Schedule[] }>('/schedules')).schedules || []
  } catch { /* the schedule badges are a convenience */ }
}
onMounted(async () => { load(); timer = setInterval(load, 10000); try { settings.value = await api.get('/settings') } catch { /* ignore */ } })
onUnmounted(() => clearInterval(timer))
async function action(c: any, a: string) {
  try { await api.post(`/docker/containers/${c.id}/${a}`); toast.success(t('docker.actionDone', { action: a })); await load() } catch (e) { toast.error(apiErrorText(e)) }
}
async function showLogs(c: any) {
  try { const r = await api.get(`/docker/containers/${c.id}/logs?tail=300`); logs.value = { open: true, name: c.name, text: r.logs || '' } } catch (e) { toast.error(apiErrorText(e)) }
}

// ----- compose updates
async function updateProject(p: any) {
  const r = await confirmDialog({
    title: t('docker.updateConfirmTitle', { name: p.name }), message: t('docker.updateConfirm'), confirmText: t('docker.update'), checkbox: t('docker.updatePrune'),
  })
  if (!r.ok) return
  updating.add(p.name)
  try {
    const res = await api.post<{ ok: boolean; log: string }>(`/docker/projects/${encodeURIComponent(p.name)}/update`, { prune: r.checked })
    showResult(t('docker.updateLog', { name: p.name }), t('docker.updateDone', { name: p.name }), true, res.log || '')
    toast.success(t('docker.updateDone', { name: p.name }))
  } catch (e: any) {
    showResult(t('docker.updateLog', { name: p.name }), '', false, e?.data?.log || '', composeErrorText(e))
    toast.error(t('docker.updateFailed', { name: p.name }))
  } finally {
    updating.delete(p.name)
    load()
  }
}

// ----- images
const images = reactive({
  open: false, loading: false, list: [] as DockerImage[], total: 0, unused: { count: 0, size: 0 }, onlyUnused: false, busy: '',
})
const shownImages = computed(() => (images.onlyUnused ? images.list.filter((i) => !i.in_use) : images.list))
async function loadImages() {
  images.loading = true
  try {
    const r = await api.get<{ images: DockerImage[]; total_size: number; unused: { count: number; size: number } }>('/docker/images')
    images.list = r.images || []
    images.total = r.total_size || 0
    images.unused = r.unused || { count: 0, size: 0 }
  } catch (e) { toast.error(apiErrorText(e)) } finally { images.loading = false }
}
function openImages() {
  images.open = true
  images.onlyUnused = false
  loadImages()
}
function imageName(img: DockerImage): string {
  if (img.tags.length) return img.tags[0]
  if (img.repos.length) return t('docker.imageNoTag', { repo: img.repos[0] })
  return t('docker.imageUntagged')
}
async function removeImage(img: DockerImage) {
  const r = await confirmDialog({
    title: t('docker.imageDelete'), message: t('docker.imageDeleteConfirm', { name: imageName(img), size: fmtBytes(img.size) }), danger: true, confirmText: t('common.delete'),
  })
  if (!r.ok) return
  images.busy = img.id
  try {
    await api.del(`/docker/images/${encodeURIComponent(img.id)}`)
    toast.success(t('docker.imageDeleted'))
  } catch (e) { toast.error(apiErrorText(e)) } finally {
    images.busy = ''
    await Promise.all([loadImages(), load()])
  }
}
async function pruneImages() {
  const r = await confirmDialog({
    title: t('docker.imagesPruneTitle'), message: t('docker.imagesPruneConfirm', { count: images.unused.count }, images.unused.count), danger: true, confirmText: t('docker.imagesPrune'),
  })
  if (!r.ok) return
  images.busy = 'prune'
  try {
    const res = await api.post<{ removed: number; reclaimed: number }>('/docker/images/prune')
    toast.success(t('docker.imagesPruned', { count: res.removed, size: fmtBytes(res.reclaimed) }, res.removed))
  } catch (e) { toast.error(apiErrorText(e)) } finally {
    images.busy = ''
    await Promise.all([loadImages(), load()])
  }
}

// ----- deploying compose files
const MAX_FILE_BYTES = 512 * 1024
const deploy = reactive({ open: false, edit: false, name: '', compose: '', env: '', busy: false, touched: false, error: '', log: '' })
const deployError = ref<HTMLElement | null>(null)
/** The error text for a failed compose step: the log shows the details. */
function composeErrorText(e: any): string {
  const code = e?.code as string | undefined
  if (e?.data?.log && code) {
    const key = `errors.${code}`
    const text = t(key)
    if (text !== key) return text
  }
  return apiErrorText(e)
}
const deployNameOk = computed(() => /^[a-z0-9][a-z0-9_-]{0,62}$/.test(deploy.name))
const deployPath = computed(() => `${info.value?.compose_dir || '/srv/compose'}/${deploy.name || '<name>'}/compose.yaml`)
function openDeploy() {
  Object.assign(deploy, { open: true, edit: false, name: '', compose: '', env: '', busy: false, touched: false, error: '', log: '' })
}
async function openEdit(p: any) {
  try {
    const f = await api.get<{ compose: string; env: string }>(`/docker/projects/${encodeURIComponent(p.name)}/compose`)
    Object.assign(deploy, { open: true, edit: true, name: p.name, compose: f.compose || '', env: f.env || '', busy: false, touched: false, error: '', log: '' })
  } catch (e) { toast.error(apiErrorText(e)) }
}
/** Loads a file from the user's computer into one of the two text fields. */
async function loadFile(e: Event, target: 'compose' | 'env') {
  const input = e.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  if (!file) return
  if (file.size > MAX_FILE_BYTES) { toast.error(t('docker.fileTooLarge')); return }
  deploy[target] = await file.text()
}
async function submitDeploy() {
  deploy.touched = true
  if ((!deploy.edit && !deployNameOk.value) || !deploy.compose.trim()) return
  const name = deploy.name
  deploy.busy = true
  deploy.error = ''
  deploy.log = ''
  try {
    const body = { compose: deploy.compose, env: deploy.env }
    const res = deploy.edit
      ? await api.put<{ log: string }>(`/docker/projects/${encodeURIComponent(name)}/compose`, body)
      : await api.post<{ log: string }>('/docker/projects', { name, ...body })
    deploy.open = false
    showResult(t('docker.deployLog', { name }), t('docker.deployDone', { name }), true, res.log || '')
    toast.success(t('docker.deployDone', { name }))
  } catch (e: any) {
    // the dialog stays open so that the file can be corrected
    deploy.error = composeErrorText(e)
    deploy.log = e?.data?.log || ''
    await nextTick()
    deployError.value?.scrollIntoView({ block: 'start', behavior: 'smooth' })
  } finally {
    deploy.busy = false
    load()
  }
}
/** Starts a deployed project that has no containers, with the files as they are. */
async function startProject(p: any) {
  updating.add(p.name)
  try {
    const f = await api.get<{ compose: string; env: string }>(`/docker/projects/${encodeURIComponent(p.name)}/compose`)
    const res = await api.put<{ log: string }>(`/docker/projects/${encodeURIComponent(p.name)}/compose`, { compose: f.compose, env: f.env })
    showResult(t('docker.deployLog', { name: p.name }), t('docker.deployDone', { name: p.name }), true, res.log || '')
  } catch (e: any) {
    showResult(t('docker.deployLog', { name: p.name }), '', false, e?.data?.log || '', composeErrorText(e))
  } finally {
    updating.delete(p.name)
    load()
  }
}

// ----- removing deployed projects
const removal = reactive({ open: false, name: '', volumes: false, files: true, busy: false })
function openRemove(p: any) {
  Object.assign(removal, { open: true, name: p.name, volumes: false, files: true, busy: false })
}
async function submitRemove() {
  const name = removal.name
  removal.busy = true
  try {
    const q = new URLSearchParams()
    if (removal.volumes) q.set('volumes', '1')
    if (removal.files) q.set('files', '1')
    const res = await api.del<{ log: string }>(`/docker/projects/${encodeURIComponent(name)}${q.size ? '?' + q : ''}`)
    removal.open = false
    showResult(t('docker.removeLog', { name }), t('docker.removed', { name }), true, res.log || '')
    toast.success(t('docker.removed', { name }))
  } catch (e: any) {
    removal.open = false
    showResult(t('docker.removeLog', { name }), '', false, e?.data?.log || '', composeErrorText(e))
  } finally {
    removal.busy = false
    load()
  }
}

function scheduleOf(p: any): Schedule | undefined {
  return composeScheduleFor(schedules.value, p.name)
}
function scheduleBadge(p: any): { cls: string; text: string } | null {
  if (!p.name) return null
  const s = scheduleOf(p)
  if (!s) return null
  if (!s.enabled) return { cls: '', text: t('docker.schedulePaused') }
  if (s.running) return { cls: 'accent', text: t('schedules.state.running') }
  return { cls: 'accent', text: s.next_run ? t('docker.scheduleNext', { when: fmtDate(s.next_run, currentLocale()) }) : t('docker.schedule') }
}
function lastRunBadge(p: any): { cls: string; text: string } | null {
  const s = scheduleOf(p)
  if (!s?.last_run) return null
  const st = runState(s.last_run)
  const cls = st === 'success' ? 'success' : st === 'failed' ? 'danger' : st === 'skipped' ? 'warn' : 'accent'
  return { cls, text: `${t('schedules.lastRun')}: ${t(`schedules.state.${st}`)} · ${fmtDate(s.last_run.started, currentLocale())}` }
}
function openSchedule(p: any) {
  const ex = scheduleOf(p) || null
  sched.open = true
  sched.project = p.name
  sched.existing = ex
  sched.cron = ex?.cron || DEFAULT_CRON
  sched.preset = ex ? presetFor(ex.cron) : 'daily'
  sched.prune = !!(ex?.params as any)?.prune
  sched.enabled = ex ? ex.enabled : true
  sched.touched = false
}
function onPreset(e: Event) {
  const preset = (e.target as HTMLSelectElement).value as CronPreset
  sched.preset = preset
  sched.cron = cronForPreset(preset, sched.cron)
}
async function saveSchedule() {
  sched.touched = true
  if (!cronLooksValid(sched.cron)) return
  sched.busy = true
  try {
    const spec = composeScheduleSpec(sched.project, sched.cron, { prune: sched.prune, enabled: sched.enabled, name: sched.existing?.name })
    if (sched.existing) await api.put(`/schedules/${sched.existing.id}`, spec)
    else await api.post('/schedules', spec)
    toast.success(t('docker.scheduleSaved'))
    sched.open = false
    await load()
  } catch (e) { toast.error(apiErrorText(e)) } finally { sched.busy = false }
}
async function deleteSchedule() {
  if (!sched.existing) return
  const r = await confirmDialog({ title: t('schedules.deleteTitle'), message: t('docker.scheduleDeleteConfirm', { name: sched.project }), danger: true, confirmText: t('common.delete') })
  if (!r.ok) return
  sched.busy = true
  try {
    await api.del(`/schedules/${sched.existing.id}`)
    toast.success(t('docker.scheduleDeleted'))
    sched.open = false
    await load()
  } catch (e) { toast.error(apiErrorText(e)) } finally { sched.busy = false }
}
</script>

<template>
  <div v-if="info && !info.available" class="alert warn"><TriangleAlert /> {{ t('docker.unavailable') }} <span v-if="info.error" class="xs">({{ info.error }})</span></div>
  <div class="grid grid-4" v-if="info?.available">
    <div class="card tile"><div class="ico" style="--c1:#38bdf8;--c2:#0284c7"><Container /></div><div><div class="val">{{ info.info.version }}</div><div class="lbl">{{ t('docker.engine') }}</div></div></div>
    <div class="card tile"><div class="ico" style="--c1:#a78bfa;--c2:#7c3aed"><Layers /></div><div><div class="val">{{ info.info.compose_version || '–' }}</div><div class="lbl">{{ t('docker.compose') }}</div></div></div>
    <div class="card tile"><div class="ico" style="--c1:#34d399;--c2:#059669"><Play /></div><div><div class="val">{{ info.info.containers_running }} <span class="muted small">/ {{ info.info.containers }}</span></div><div class="lbl">{{ t('docker.containers') }} {{ t('docker.running') }}</div></div></div>
    <div class="card tile clickable" role="button" tabindex="0" :title="t('docker.imagesOpen')" @click="openImages" @keydown.enter="openImages" @keydown.space.prevent="openImages">
      <div class="ico" style="--c1:#fb923c;--c2:#ea580c"><Images /></div>
      <div><div class="val">{{ info.info.images }}</div><div class="lbl">{{ t('docker.images') }} · <span class="accent-text">{{ t('docker.imagesManage') }}</span></div></div>
    </div>
  </div>
  <div class="flex between flex-wrap" style="gap: 0.6rem">
    <p class="small muted" style="margin: 0; flex: 1 1 320px">{{ t('docker.hint', { group: settings?.ldap?.docker_group || 'nas-docker', dir: info?.compose_dir || '/srv/compose' }) }}</p>
    <div class="flex" style="gap: 0.4rem">
      <button v-if="info?.available" class="btn sm primary" @click="openDeploy"><Plus /> {{ t('docker.deploy') }}</button>
      <button class="btn sm" :title="t('common.refresh')" @click="load"><RefreshCw /></button>
    </div>
  </div>
  <div v-for="p in data.projects" :key="p.name || '_'" class="card pad-0">
    <div class="flex between flex-wrap" style="padding: 0.8rem 1rem; border-bottom: 1px solid var(--border); gap: 0.6rem">
      <div class="col" style="gap: 0.25rem; min-width: 0">
        <h2 class="flex"><Layers v-if="p.name" width="18" height="18" style="color: var(--accent)" /><Container v-else width="18" height="18" style="color: var(--accent)" /> {{ p.name ? t('docker.project') + ': ' + p.name : t('docker.standalone') }}</h2>
        <div v-if="p.name" class="xs muted mono truncate" :title="(p.config_files || []).join(', ')">{{ p.updatable || p.managed ? (p.config_files || []).join(', ') : t('docker.notUpdatable') }}</div>
      </div>
      <div class="flex flex-wrap" style="gap: 0.4rem; align-items: center">
        <span v-if="scheduleBadge(p)" class="badge" :class="scheduleBadge(p)!.cls"><CalendarClock /> {{ scheduleBadge(p)!.text }}</span>
        <span v-if="lastRunBadge(p)" class="badge" :class="lastRunBadge(p)!.cls">{{ lastRunBadge(p)!.text }}</span>
        <span class="badge" :class="p.running ? 'success' : ''">{{ p.running }} / {{ p.containers.length }} {{ t('docker.running') }}</span>
        <template v-if="p.name">
          <template v-if="p.managed">
            <button class="btn sm" :disabled="updating.has(p.name)" @click="openEdit(p)"><Pencil /> {{ t('common.edit') }}</button>
            <button class="btn sm danger-text" :disabled="updating.has(p.name)" @click="openRemove(p)"><Trash2 /> {{ t('docker.remove') }}</button>
          </template>
          <button class="btn sm" :title="t('docker.schedule')" @click="openSchedule(p)"><CalendarClock /> {{ t('docker.schedule') }}</button>
          <button v-if="p.managed && !p.containers.length" class="btn sm primary" :disabled="updating.has(p.name)" @click="startProject(p)">
            <span v-if="updating.has(p.name)" class="spinner" style="width: 14px; height: 14px; border-width: 2px; border-top-color: #fff" /><Play v-else />
            {{ updating.has(p.name) ? t('docker.deploying') : t('docker.start') }}
          </button>
          <button v-else class="btn sm primary" :disabled="!p.updatable || updating.has(p.name)" :title="p.updatable ? t('docker.update') : t('docker.notUpdatable')" @click="updateProject(p)">
            <span v-if="updating.has(p.name)" class="spinner" style="width: 14px; height: 14px; border-width: 2px; border-top-color: #fff" /><CloudDownload v-else />
            {{ updating.has(p.name) ? t('docker.updating') : t('docker.update') }}
          </button>
        </template>
      </div>
    </div>
    <div v-if="!p.containers.length" class="small muted" style="padding: 0.9rem 1rem">{{ t('docker.stopped') }}</div>
    <table v-else class="tbl">
      <thead><tr><th>{{ t('common.name') }}</th><th>{{ t('docker.image') }}</th><th>{{ t('common.status') }}</th><th>{{ t('docker.ports') }}</th><th></th></tr></thead>
      <tbody>
        <tr v-for="c in p.containers" :key="c.id">
          <td><div class="bold">{{ c.name }}</div><div class="xs muted mono">{{ c.id }}</div></td>
          <td class="small mono truncate" style="max-width: 260px">{{ c.image }}</td>
          <td><span class="badge" :class="c.state === 'running' ? 'success' : c.state === 'exited' ? '' : 'warn'"><span class="dot" :class="c.state === 'running' ? 'on' : 'off'" /> {{ c.status }}</span></td>
          <td class="small mono">{{ c.ports.join(', ') }}</td>
          <td class="actions">
            <button v-if="c.state !== 'running'" class="btn sm icon ghost success-text" :title="t('docker.start')" @click="action(c, 'start')"><Play /></button>
            <button v-else class="btn sm icon ghost danger-text" :title="t('docker.stop')" @click="action(c, 'stop')"><Square /></button>
            <button class="btn sm icon ghost" :title="t('docker.restart')" @click="action(c, 'restart')"><RotateCw /></button>
            <button class="btn sm icon ghost" :title="t('docker.logs')" @click="showLogs(c)"><FileText /></button>
          </td>
        </tr>
      </tbody>
    </table>
  </div>
  <div v-if="data.available && !data.projects?.length" class="card empty"><Container /><div>{{ t('docker.noContainers') }}</div></div>
  <Modal v-if="logs.open" :title="t('docker.logsOf', { name: logs.name })" size="lg" @close="logs.open = false"><pre>{{ logs.text || '…' }}</pre></Modal>

  <Modal v-if="result.open" :title="result.title" size="lg" @close="result.open = false">
    <div class="alert" :class="result.ok ? 'success' : 'danger'">
      <CircleCheck v-if="result.ok" /><CircleX v-else />
      <span>{{ result.ok ? result.okText : result.error }}</span>
    </div>
    <pre v-if="result.log">{{ result.log }}</pre>
    <template #footer><button class="btn" @click="result.open = false">{{ t('common.close') }}</button></template>
  </Modal>

  <Modal v-if="images.open" :title="t('docker.imagesTitle')" size="lg" @close="images.open = false">
    <div class="flex between flex-wrap" style="gap: 0.6rem; margin-bottom: 0.6rem">
      <div class="small">
        <div class="bold">{{ t('docker.imagesSummary', { count: images.list.length, size: fmtBytes(images.total) }, images.list.length) }}</div>
        <div class="muted">{{ images.unused.count ? t('docker.imagesUnused', { count: images.unused.count, size: fmtBytes(images.unused.size) }) : t('docker.imagesNoneUnused') }}</div>
      </div>
      <button class="btn sm danger" :disabled="!images.unused.count || !!images.busy" @click="pruneImages">
        <span v-if="images.busy === 'prune'" class="spinner" style="width: 14px; height: 14px; border-width: 2px; border-top-color: #fff" /><Trash2 v-else />
        {{ t('docker.imagesPrune') }}
      </button>
    </div>
    <label class="flex small" style="gap: 0.4rem; margin-bottom: 0.4rem"><input v-model="images.onlyUnused" type="checkbox" style="width: auto" /> {{ t('docker.imagesOnlyUnused') }}</label>
    <div class="img-list">
      <table class="tbl">
        <thead><tr><th>{{ t('docker.image') }}</th><th class="right">{{ t('docker.size') }}</th><th>{{ t('docker.created') }}</th><th>{{ t('docker.usage') }}</th><th></th></tr></thead>
        <tbody>
          <tr v-for="img in shownImages" :key="img.id">
            <td style="max-width: 320px">
              <div class="bold mono small truncate" :title="img.tags.concat(img.repos).join(', ')">{{ imageName(img) }}</div>
              <div v-if="img.tags.length > 1" class="xs muted mono truncate" :title="img.tags.slice(1).join(', ')">{{ img.tags.slice(1).join(', ') }}</div>
              <div class="xs muted mono">{{ img.short_id }}</div>
            </td>
            <td class="right small" style="white-space: nowrap">{{ fmtBytes(img.size) }}</td>
            <td class="small" style="white-space: nowrap">{{ fmtDate(img.created * 1000, currentLocale()) }}</td>
            <td class="small">
              <span v-if="img.in_use" class="badge success" :title="img.containers.join(', ')">{{ t('docker.imageUsedBy', { names: img.containers.join(', ') }) }}</span>
              <span v-else class="badge">{{ t('docker.imageUnused') }}</span>
            </td>
            <td class="actions">
              <button class="btn sm icon ghost danger-text" :disabled="img.in_use || !!images.busy" :title="img.in_use ? t('docker.imageInUse') : t('docker.imageDelete')" @click="removeImage(img)">
                <span v-if="images.busy === img.id" class="spinner" style="width: 14px; height: 14px; border-width: 2px" /><Trash2 v-else />
              </button>
            </td>
          </tr>
          <tr v-if="!shownImages.length"><td colspan="5" class="muted small">{{ images.loading ? '…' : images.onlyUnused ? t('docker.imagesNoneUnused') : t('docker.noImages') }}</td></tr>
        </tbody>
      </table>
    </div>
    <p class="xs muted" style="margin: 0.6rem 0 0">{{ t('docker.imagesHint') }}</p>
    <template #footer><button class="btn" @click="images.open = false">{{ t('common.close') }}</button></template>
  </Modal>

  <Modal v-if="deploy.open" :title="deploy.edit ? t('docker.editTitle', { name: deploy.name }) : t('docker.deployTitle')" size="lg" :no-close="deploy.busy" @close="deploy.open = false">
    <form id="composeDeploy" class="col" style="gap: 0.9rem" novalidate @submit.prevent="submitDeploy">
      <div v-if="!deploy.edit" class="field">
        <label>{{ t('docker.projectName') }}</label>
        <input v-model.trim="deploy.name" type="text" class="mono" autocomplete="off" spellcheck="false" :disabled="deploy.busy" placeholder="jellyfin" />
        <span v-if="deploy.touched && !deployNameOk" class="hint danger-text">{{ t('docker.projectNameInvalid') }}</span>
        <span v-else class="hint">{{ t('docker.projectNameHint') }}</span>
      </div>
      <div class="field">
        <div class="flex between">
          <label>compose.yaml</label>
          <label class="btn sm ghost" :class="{ disabled: deploy.busy }"><Upload /> {{ t('docker.loadFile') }}<input type="file" accept=".yaml,.yml,text/yaml,text/plain" hidden :disabled="deploy.busy" @change="loadFile($event, 'compose')" /></label>
        </div>
        <textarea v-model="deploy.compose" class="mono code" rows="16" spellcheck="false" :disabled="deploy.busy" :placeholder="'services:\n  app:\n    image: nginx:latest\n    ports:\n      - &quot;8080:80&quot;\n    restart: unless-stopped'" />
        <span v-if="deploy.touched && !deploy.compose.trim()" class="hint danger-text">{{ t('docker.composeRequired') }}</span>
        <span v-else class="hint">{{ t('docker.deployPathHint', { path: deployPath }) }}</span>
      </div>
      <div class="field">
        <div class="flex between">
          <label>.env <span class="muted">({{ t('common.optional') }})</span></label>
          <label class="btn sm ghost" :class="{ disabled: deploy.busy }"><Upload /> {{ t('docker.loadFile') }}<input type="file" hidden :disabled="deploy.busy" @change="loadFile($event, 'env')" /></label>
        </div>
        <textarea v-model="deploy.env" class="mono code" rows="4" spellcheck="false" :disabled="deploy.busy" placeholder="TZ=Europe/Berlin" />
        <span class="hint">{{ t('docker.envHint') }}</span>
      </div>
      <div v-if="deploy.busy" class="alert"><span class="spinner" style="width: 16px; height: 16px; border-width: 2px" /> <span>{{ t('docker.deployWait') }}</span></div>
      <template v-if="deploy.error">
        <div ref="deployError" class="alert danger"><CircleX /> <span>{{ deploy.error }}</span></div>
        <pre v-if="deploy.log">{{ deploy.log }}</pre>
      </template>
    </form>
    <template #footer>
      <button class="btn" type="button" :disabled="deploy.busy" @click="deploy.open = false">{{ t('common.cancel') }}</button>
      <button class="btn primary" type="submit" form="composeDeploy" :disabled="deploy.busy">{{ deploy.busy ? t('docker.deploying') : deploy.edit ? t('docker.deployRunEdit') : t('docker.deployRun') }}</button>
    </template>
  </Modal>

  <Modal v-if="removal.open" :title="t('docker.removeTitle', { name: removal.name })" :no-close="removal.busy" @close="removal.open = false">
    <p class="small">{{ t('docker.removeText') }}</p>
    <div class="form-grid">
      <ToggleRow class="span-2" v-model="removal.files" :title="t('docker.removeFiles')" :desc="t('docker.removeFilesHint')" :disabled="removal.busy" />
      <ToggleRow class="span-2" v-model="removal.volumes" :title="t('docker.removeVolumes')" :desc="t('docker.removeVolumesHint')" :disabled="removal.busy" />
    </div>
    <template #footer>
      <button class="btn" type="button" :disabled="removal.busy" @click="removal.open = false">{{ t('common.cancel') }}</button>
      <button class="btn danger" type="button" :disabled="removal.busy" @click="submitRemove">
        <span v-if="removal.busy" class="spinner" style="width: 14px; height: 14px; border-width: 2px; border-top-color: #fff" /><Trash2 v-else /> {{ t('docker.remove') }}
      </button>
    </template>
  </Modal>

  <Modal v-if="sched.open" :title="t('docker.scheduleOf', { name: sched.project })" @close="sched.open = false">
    <p class="small muted">{{ t('docker.scheduleHint') }}</p>
    <form id="composeSchedule" class="form-grid" novalidate @submit.prevent="saveSchedule">
      <div class="field">
        <label>{{ t('schedules.cron') }}</label>
        <select :value="sched.preset" :disabled="sched.busy" @change="onPreset">
          <option v-for="pr in CRON_PRESETS" :key="pr.id" :value="pr.id">{{ t(`schedules.preset.${pr.id}`) }}</option>
          <option value="custom">{{ t('schedules.preset.custom') }}</option>
        </select>
      </div>
      <div class="field">
        <label>{{ t('schedules.cronExpr') }}</label>
        <input v-model="sched.cron" type="text" class="mono" :disabled="sched.busy || sched.preset !== 'custom'" @input="sched.touched = true" />
        <span v-if="sched.touched && !cronLooksValid(sched.cron)" class="hint danger-text">{{ t('schedules.cronInvalid') }}</span>
        <span v-else class="hint">{{ t('schedules.cronHint') }}</span>
      </div>
      <ToggleRow class="span-2" v-model="sched.prune" :title="t('docker.updatePrune')" :disabled="sched.busy" />
      <ToggleRow class="span-2" v-model="sched.enabled" :title="t('schedules.enabled')" :desc="t('schedules.enabledHint')" :disabled="sched.busy" />
      <dl v-if="sched.existing" class="kv span-2 small">
        <dt>{{ t('schedules.nextRun') }}</dt><dd>{{ sched.existing.enabled && sched.existing.next_run ? fmtDate(sched.existing.next_run, currentLocale()) : t('schedules.paused') }}</dd>
        <dt>{{ t('schedules.lastRun') }}</dt>
        <dd v-if="sched.existing.last_run">
          <span class="badge" :class="runState(sched.existing.last_run) === 'success' ? 'success' : runState(sched.existing.last_run) === 'failed' ? 'danger' : 'accent'">{{ t(`schedules.state.${runState(sched.existing.last_run)}`) }}</span>
          {{ fmtDate(sched.existing.last_run.started, currentLocale()) }} <span v-if="sched.existing.last_run.message" class="muted">· {{ sched.existing.last_run.message }}</span>
        </dd>
        <dd v-else class="muted">{{ t('schedules.never') }}</dd>
      </dl>
    </form>
    <template #footer>
      <button v-if="sched.existing" class="btn danger" type="button" :disabled="sched.busy" @click="deleteSchedule"><Trash2 /> {{ t('common.delete') }}</button>
      <span class="grow" />
      <button class="btn" type="button" :disabled="sched.busy" @click="sched.open = false">{{ t('common.cancel') }}</button>
      <button class="btn primary" type="submit" form="composeSchedule" :disabled="sched.busy">{{ t('common.save') }}</button>
    </template>
  </Modal>
</template>

<style scoped>
.tile.clickable { cursor: pointer; transition: border-color 0.15s, box-shadow 0.15s; }
.tile.clickable:hover, .tile.clickable:focus-visible { border-color: var(--accent); box-shadow: 0 0 0 3px color-mix(in srgb, var(--accent) 18%, transparent); outline: none; }
.accent-text { color: var(--accent); font-weight: 600; }
.img-list { max-height: 52vh; overflow: auto; border: 1px solid var(--border); border-radius: 10px; }
.img-list .tbl thead th { position: sticky; top: 0; background: var(--surface-2); z-index: 1; }
textarea.code { font-size: 0.85rem; line-height: 1.45; tab-size: 2; white-space: pre; overflow: auto; resize: vertical; }
label.btn.disabled { opacity: 0.5; pointer-events: none; }
</style>
