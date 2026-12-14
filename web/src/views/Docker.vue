<script setup lang="ts">
import { onMounted, onUnmounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { api } from '@/api'
import { toast } from '@/composables/toast'
import { confirmDialog } from '@/composables/confirm'
import { apiErrorText, currentLocale } from '@/i18n'
import { fmtDate } from '@/utils'
import {
  composeScheduleFor, composeScheduleSpec, cronForPreset, cronLooksValid, CRON_PRESETS, DEFAULT_CRON, presetFor, runState, type CronPreset, type Schedule,
} from '@/lib/schedules'
import Modal from '@/components/ui/Modal.vue'
import ToggleRow from '@/components/ui/ToggleRow.vue'
import { Container, Play, Square, RotateCw, FileText, RefreshCw, TriangleAlert, Layers, CloudDownload, CalendarClock, Trash2, CircleCheck, CircleX } from 'lucide-vue-next'

const { t } = useI18n()
const info = ref<any>(null)
const data = ref<any>({ available: true, projects: [] })
const schedules = ref<Schedule[]>([])
const logs = ref<{ open: boolean; name: string; text: string }>({ open: false, name: '', text: '' })
const settings = ref<any>(null)
/** Project names with an update in progress (the button shows a spinner). */
const updating = reactive(new Set<string>())
const result = ref<{ open: boolean; name: string; ok: boolean; log: string; error: string }>({ open: false, name: '', ok: true, log: '', error: '' })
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
    result.value = { open: true, name: p.name, ok: true, log: res.log || '', error: '' }
    toast.success(t('docker.updateDone', { name: p.name }))
  } catch (e: any) {
    result.value = { open: true, name: p.name, ok: false, log: e?.data?.log || '', error: apiErrorText(e) }
    toast.error(t('docker.updateFailed', { name: p.name }))
  } finally {
    updating.delete(p.name)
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
    <div class="card tile"><div class="ico" style="--c1:#fb923c;--c2:#ea580c"><FileText /></div><div><div class="val">{{ info.info.images }}</div><div class="lbl">{{ t('docker.images') }}</div></div></div>
  </div>
  <div class="flex between"><p class="small muted">{{ t('docker.hint', { group: settings?.ldap?.docker_group || 'nas-docker' }) }}</p><button class="btn sm" @click="load"><RefreshCw /></button></div>
  <div v-for="p in data.projects" :key="p.name || '_'" class="card pad-0">
    <div class="flex between flex-wrap" style="padding: 0.8rem 1rem; border-bottom: 1px solid var(--border); gap: 0.6rem">
      <div class="col" style="gap: 0.25rem; min-width: 0">
        <h2 class="flex"><Layers v-if="p.name" width="18" height="18" style="color: var(--accent)" /><Container v-else width="18" height="18" style="color: var(--accent)" /> {{ p.name ? t('docker.project') + ': ' + p.name : t('docker.standalone') }}</h2>
        <div v-if="p.name" class="xs muted mono truncate" :title="(p.config_files || []).join(', ')">{{ p.updatable ? (p.config_files || []).join(', ') : t('docker.notUpdatable') }}</div>
      </div>
      <div class="flex flex-wrap" style="gap: 0.4rem; align-items: center">
        <span v-if="scheduleBadge(p)" class="badge" :class="scheduleBadge(p)!.cls"><CalendarClock /> {{ scheduleBadge(p)!.text }}</span>
        <span v-if="lastRunBadge(p)" class="badge" :class="lastRunBadge(p)!.cls">{{ lastRunBadge(p)!.text }}</span>
        <span class="badge" :class="p.running ? 'success' : ''">{{ p.running }} / {{ p.containers.length }} {{ t('docker.running') }}</span>
        <template v-if="p.name">
          <button class="btn sm" :title="t('docker.schedule')" @click="openSchedule(p)"><CalendarClock /> {{ t('docker.schedule') }}</button>
          <button class="btn sm primary" :disabled="!p.updatable || updating.has(p.name)" :title="p.updatable ? t('docker.update') : t('docker.notUpdatable')" @click="updateProject(p)">
            <span v-if="updating.has(p.name)" class="spinner" style="width: 14px; height: 14px; border-width: 2px; border-top-color: #fff" /><CloudDownload v-else />
            {{ updating.has(p.name) ? t('docker.updating') : t('docker.update') }}
          </button>
        </template>
      </div>
    </div>
    <table class="tbl">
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
  <div v-if="data.available && !data.projects.length" class="card empty"><Container /><div>{{ t('docker.noContainers') }}</div></div>
  <Modal v-if="logs.open" :title="t('docker.logsOf', { name: logs.name })" size="lg" @close="logs.open = false"><pre>{{ logs.text || '…' }}</pre></Modal>

  <Modal v-if="result.open" :title="t('docker.updateLog', { name: result.name })" size="lg" @close="result.open = false">
    <div class="alert" :class="result.ok ? 'success' : 'danger'">
      <CircleCheck v-if="result.ok" /><CircleX v-else />
      <span>{{ result.ok ? t('docker.updateDone', { name: result.name }) : result.error }}</span>
    </div>
    <pre>{{ result.log || '…' }}</pre>
    <template #footer><button class="btn" @click="result.open = false">{{ t('common.close') }}</button></template>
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
