<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { api } from '@/api'
import { toast } from '@/composables/toast'
import { confirmDialog } from '@/composables/confirm'
import { apiErrorText, currentLocale } from '@/i18n'
import { fmtDate, fmtDuration } from '@/utils'
import { defaults, localize, prepareForSave, validate, type FieldSpec, type Values } from '@/lib/schemaForm'
import {
  COMPOSE_UPDATE_KIND, CRON_PRESETS, cronForPreset, cronLooksValid, DEFAULT_CRON, DEFAULT_TIMEOUT_MINUTES, groupSchedules, kindOf, presetFor, runDuration, runState,
  toSpec, type CronPreset, type JobKind, type Run, type Schedule, type ScheduleSpec,
} from '@/lib/schedules'
import Modal from '@/components/ui/Modal.vue'
import Toggle from '@/components/ui/Toggle.vue'
import ToggleRow from '@/components/ui/ToggleRow.vue'
import SchemaForm from '@/components/SchemaForm.vue'
import { CalendarClock, Plus, RefreshCw, Play, History, Pencil, Trash2, TriangleAlert, X, ChevronDown, ChevronRight } from 'lucide-vue-next'

const { t, locale } = useI18n()
const kinds = ref<JobKind[]>([])
const schedules = ref<Schedule[]>([])
const projects = ref<string[]>([])
const loading = ref(true)
let timer: ReturnType<typeof setTimeout> | null = null

const groups = computed(() => groupSchedules(schedules.value, kinds.value))
const anyRunning = computed(() => schedules.value.some((s) => s.running))

async function load(silent = false) {
  try {
    const [k, s] = await Promise.all([api.get<{ kinds: JobKind[] }>('/jobs'), api.get<{ schedules: Schedule[] }>('/schedules')])
    kinds.value = k.kinds || []
    schedules.value = s.schedules || []
  } catch (e) {
    if (!silent) toast.error(apiErrorText(e))
  } finally {
    loading.value = false
  }
  if (drawer.open) await loadRuns(true)
  schedule()
}
function schedule() {
  if (timer) clearTimeout(timer)
  timer = setTimeout(() => load(true), anyRunning.value || drawer.open ? 3000 : 15000)
}
async function loadProjects() {
  try {
    const d = await api.get<{ projects: { name: string; updatable: boolean }[] }>('/docker/containers')
    projects.value = (d.projects || []).filter((p) => p.name && p.updatable).map((p) => p.name)
  } catch { /* no suggestions then */ }
}
onMounted(() => { load(); loadProjects() })
onUnmounted(() => { if (timer) clearTimeout(timer) })

function kindLabel(kind: string): string {
  return localize(kindOf(kinds.value, kind)?.label, locale.value, kind)
}
function sourceLabel(source: string): string {
  if (source === 'core' || source === 'orphaned') return t(`schedules.source.${source}`)
  return t('schedules.plugin', { id: source.replace(/^plugin:/, '') })
}
function cronLabel(cron: string): string {
  const p = presetFor(cron)
  return p === 'custom' ? cron : t(`schedules.preset.${p}`)
}
function stateClass(s: ReturnType<typeof runState>): string {
  return s === 'success' ? 'success' : s === 'failed' ? 'danger' : s === 'skipped' ? 'warn' : s === 'running' ? 'accent' : ''
}
function paramSummary(s: Schedule): string {
  const specs = kindOf(kinds.value, s.kind)?.params || []
  const entries = Object.entries(s.params || {}).filter(([, v]) => v !== '' && v !== null && v !== undefined && v !== false)
  if (!entries.length) return ''
  return entries.map(([k, v]) => `${localize(specs.find((p) => p.key === k)?.label, locale.value, k)}: ${v === true ? '✓' : String(v)}`).join(' · ')
}

// ----- enable / run / delete
async function toggle(s: Schedule, enabled: boolean) {
  try {
    const updated = await api.put<Schedule>(`/schedules/${s.id}`, { ...toSpec(s), enabled })
    Object.assign(s, updated)
  } catch (e) { toast.error(apiErrorText(e)) }
}
async function runNow(s: Schedule) {
  try {
    await api.post(`/schedules/${s.id}/run`)
    toast.success(t('schedules.started'))
    await load(true)
    if (drawer.open && drawer.schedule?.id === s.id) await loadRuns(true)
  } catch (e) { toast.error(apiErrorText(e)) }
}
async function remove(s: Schedule) {
  const r = await confirmDialog({ title: t('schedules.deleteTitle'), message: t('schedules.deleteConfirm', { name: s.name }), danger: true, confirmText: t('common.delete') })
  if (!r.ok) return
  try {
    await api.del(`/schedules/${s.id}`)
    toast.success(t('schedules.deleted'))
    if (drawer.schedule?.id === s.id) drawer.open = false
    await load(true)
  } catch (e) { toast.error(apiErrorText(e)) }
}

// ----- editor (create + edit)
const editor = reactive({
  open: false, id: '' as string, name: '', kind: '', preset: 'daily' as CronPreset, cron: DEFAULT_CRON, enabled: true, timeout: DEFAULT_TIMEOUT_MINUTES,
  params: {} as Values, busy: false, showErrors: false, serverErrors: {} as Record<string, string>,
})
const editorKind = computed(() => kindOf(kinds.value, editor.kind))
const editorFields = computed<FieldSpec[]>(() => editorKind.value?.params || [])
const suggestions = computed(() => (editor.kind === COMPOSE_UPDATE_KIND ? { project: projects.value } : undefined))
const cronOk = computed(() => cronLooksValid(editor.cron))
const timeoutOk = computed(() => Number.isInteger(editor.timeout) && editor.timeout >= 1 && editor.timeout <= 1440)

function openCreate() {
  const first = kinds.value[0]?.kind || ''
  Object.assign(editor, { open: true, id: '', name: '', kind: first, preset: 'daily', cron: DEFAULT_CRON, enabled: true, timeout: DEFAULT_TIMEOUT_MINUTES, busy: false, showErrors: false, serverErrors: {} })
  editor.params = defaults(kindOf(kinds.value, first)?.params || [])
}
function openEdit(s: Schedule) {
  Object.assign(editor, {
    open: true, id: s.id, name: s.name, kind: s.kind, preset: presetFor(s.cron), cron: s.cron, enabled: s.enabled, timeout: s.timeout_minutes || DEFAULT_TIMEOUT_MINUTES,
    busy: false, showErrors: false, serverErrors: {},
  })
  editor.params = { ...defaults(kindOf(kinds.value, s.kind)?.params || []), ...(s.params || {}) }
}
function onKind(e: Event) {
  editor.kind = (e.target as HTMLSelectElement).value
  editor.params = defaults(editorFields.value)
  editor.serverErrors = {}
}
function onPreset(e: Event) {
  editor.preset = (e.target as HTMLSelectElement).value as CronPreset
  editor.cron = cronForPreset(editor.preset, editor.cron)
}
async function save() {
  editor.showErrors = true
  editor.serverErrors = {}
  if (!editor.name.trim() || !editor.kind || !cronOk.value || !timeoutOk.value || Object.keys(validate(editorFields.value, editor.params)).length) {
    toast.error(t('schedules.fixErrors'))
    return
  }
  const spec: ScheduleSpec = {
    name: editor.name.trim(), kind: editor.kind, cron: editor.cron.trim(), enabled: editor.enabled, timeout_minutes: editor.timeout,
    params: prepareForSave(editorFields.value, editor.params),
  }
  editor.busy = true
  try {
    if (editor.id) await api.put(`/schedules/${editor.id}`, spec)
    else await api.post('/schedules', spec)
    toast.success(t(editor.id ? 'schedules.saved' : 'schedules.created'))
    editor.open = false
    await load(true)
  } catch (e: any) {
    if (e?.code === 'invalid_params') {
      // "invalid parameters: parameter "keep" must be at least 1" → attach the message to the field when it names one
      const m = /parameter "([^"]+)"/.exec(e.message || '')
      if (m) editor.serverErrors = { [m[1]]: e.message }
    }
    toast.error(apiErrorText(e))
  } finally {
    editor.busy = false
  }
}

// ----- runs drawer
const drawer = reactive({ open: false, schedule: null as Schedule | null, runs: [] as Run[], loading: false, expanded: '' as string })
async function openRuns(s: Schedule) {
  drawer.open = true
  drawer.schedule = s
  drawer.runs = []
  drawer.expanded = ''
  await loadRuns()
}
async function loadRuns(silent = false) {
  if (!drawer.schedule) return
  drawer.loading = !silent
  try {
    const r = await api.get<{ runs: Run[] }>(`/schedules/${drawer.schedule.id}/runs`)
    drawer.runs = r.runs || []
    if (!drawer.expanded && drawer.runs.length) drawer.expanded = drawer.runs[0].id
  } catch (e) {
    if (!silent) toast.error(apiErrorText(e))
  } finally {
    drawer.loading = false
  }
}
function closeDrawer() {
  drawer.open = false
  drawer.schedule = null
}
function duration(r: Run): string {
  const d = runDuration(r)
  return d === undefined ? '–' : d < 60 ? `${d} s` : fmtDuration(d, currentLocale())
}
</script>

<template>
  <div class="flex between flex-wrap" style="gap: 0.6rem">
    <p class="small muted" style="max-width: 70ch">{{ t('schedules.pageHint') }}</p>
    <div class="btn-row">
      <button class="btn sm" :title="t('common.refresh')" @click="load()"><RefreshCw /></button>
      <button class="btn sm primary" :disabled="!kinds.length" @click="openCreate"><Plus /> {{ t('schedules.new') }}</button>
    </div>
  </div>

  <div v-if="!loading && !schedules.length" class="card empty">
    <CalendarClock />
    <div>{{ t('schedules.empty') }}</div>
    <div class="small muted mt-1">{{ t('schedules.emptyHint') }}</div>
  </div>

  <div v-for="g in groups" :key="g.source" class="card pad-0">
    <div class="flex between" style="padding: 0.8rem 1rem; border-bottom: 1px solid var(--border)">
      <h2 class="flex"><CalendarClock width="18" height="18" style="color: var(--accent)" /> {{ sourceLabel(g.source) }}</h2>
      <span class="badge">{{ t('schedules.count', { n: g.schedules.length }) }}</span>
    </div>
    <table class="tbl" style="min-width: 960px">
      <thead>
        <tr><th>{{ t('common.name') }}</th><th>{{ t('schedules.kind') }}</th><th>{{ t('schedules.cron') }}</th><th>{{ t('schedules.enabled') }}</th><th>{{ t('schedules.nextRun') }}</th><th>{{ t('schedules.lastRun') }}</th><th></th></tr>
      </thead>
      <tbody>
        <tr v-for="s in g.schedules" :key="s.id">
          <td>
            <div class="bold">{{ s.name }}</div>
            <div v-if="paramSummary(s)" class="xs muted truncate" style="max-width: 280px" :title="paramSummary(s)">{{ paramSummary(s) }}</div>
          </td>
          <td>
            <div class="small">{{ kindLabel(s.kind) }}</div>
            <div class="xs muted mono">{{ s.kind }}</div>
            <span v-if="s.orphaned" class="badge warn mt-1" :title="t('schedules.orphanedHint')"><TriangleAlert /> {{ t('schedules.orphaned') }}</span>
          </td>
          <td><div class="small">{{ cronLabel(s.cron) }}</div><div v-if="presetFor(s.cron) !== 'custom'" class="xs muted mono">{{ s.cron }}</div></td>
          <td><Toggle :model-value="s.enabled" :disabled="s.orphaned && !s.enabled" @update:model-value="toggle(s, $event)" /></td>
          <td class="small">{{ s.enabled && s.next_run ? fmtDate(s.next_run, currentLocale()) : t('schedules.paused') }}</td>
          <td>
            <template v-if="s.last_run">
              <span class="badge" :class="stateClass(runState(s.last_run))"><span v-if="s.running" class="spinner" style="width: 10px; height: 10px; border-width: 2px" /> {{ t(`schedules.state.${runState(s.last_run)}`) }}</span>
              <div class="xs muted mt-1">{{ fmtDate(s.last_run.started, currentLocale()) }}</div>
              <div v-if="s.last_run.message" class="xs truncate" style="max-width: 260px" :title="s.last_run.message">{{ s.last_run.message }}</div>
            </template>
            <span v-else class="small muted">{{ t('schedules.never') }}</span>
          </td>
          <td class="actions">
            <button class="btn sm icon ghost" :title="t('schedules.runNow')" :disabled="s.orphaned || s.running" @click="runNow(s)"><Play /></button>
            <button class="btn sm icon ghost" :title="t('schedules.runs')" @click="openRuns(s)"><History /></button>
            <button class="btn sm icon ghost" :title="t('schedules.edit')" @click="openEdit(s)"><Pencil /></button>
            <button class="btn sm icon ghost danger-text" :title="t('common.delete')" @click="remove(s)"><Trash2 /></button>
          </td>
        </tr>
      </tbody>
    </table>
  </div>

  <Modal v-if="editor.open" :title="editor.id ? t('schedules.edit') : t('schedules.new')" size="lg" @close="editor.open = false">
    <form id="scheduleForm" novalidate @submit.prevent="save">
      <div class="form-grid">
        <div class="field">
          <label>{{ t('common.name') }} <span class="danger-text">*</span></label>
          <input v-model="editor.name" type="text" maxlength="80" :disabled="editor.busy" />
          <span v-if="editor.showErrors && !editor.name.trim()" class="hint danger-text">{{ t('plugins.validation.required') }}</span>
        </div>
        <div class="field">
          <label>{{ t('schedules.kind') }} <span class="danger-text">*</span></label>
          <select :value="editor.kind" :disabled="editor.busy || !!editor.id" @change="onKind">
            <option v-if="editor.id && !editorKind" :value="editor.kind">{{ editor.kind }}</option>
            <option v-for="k in kinds" :key="k.kind" :value="k.kind">{{ localize(k.label, locale, k.kind) }}</option>
          </select>
          <span v-if="editorKind?.description" class="hint">{{ localize(editorKind.description, locale) }}</span>
          <span v-else-if="editor.id && !editorKind" class="hint warn-text">{{ t('schedules.orphanedHint') }}</span>
        </div>
      </div>
      <template v-if="editorFields.length">
        <div class="label mt-2 mb-1">{{ t('schedules.params') }}</div>
        <SchemaForm v-model="editor.params" :fields="editorFields" :errors="editor.serverErrors" :show-all-errors="editor.showErrors" :disabled="editor.busy" :suggestions="suggestions" />
      </template>
      <div class="form-grid mt-2">
        <div class="field">
          <label>{{ t('schedules.cron') }}</label>
          <select :value="editor.preset" :disabled="editor.busy" @change="onPreset">
            <option v-for="pr in CRON_PRESETS" :key="pr.id" :value="pr.id">{{ t(`schedules.preset.${pr.id}`) }}</option>
            <option value="custom">{{ t('schedules.preset.custom') }}</option>
          </select>
        </div>
        <div class="field">
          <label>{{ t('schedules.cronExpr') }}</label>
          <input v-model="editor.cron" type="text" class="mono" :disabled="editor.busy || editor.preset !== 'custom'" />
          <span v-if="editor.showErrors && !cronOk" class="hint danger-text">{{ t('schedules.cronInvalid') }}</span>
          <span v-else class="hint">{{ t('schedules.cronHint') }}</span>
        </div>
        <div class="field">
          <label>{{ t('schedules.timeout') }}</label>
          <input v-model.number="editor.timeout" type="number" min="1" max="1440" step="1" :disabled="editor.busy" />
          <span v-if="editor.showErrors && !timeoutOk" class="hint danger-text">{{ t('plugins.validation.integer') }}</span>
          <span v-else class="hint">{{ t('schedules.timeoutHint') }}</span>
        </div>
        <ToggleRow class="span-2" v-model="editor.enabled" :title="t('schedules.enabled')" :desc="t('schedules.enabledHint')" :disabled="editor.busy" />
      </div>
    </form>
    <template #footer>
      <button class="btn" type="button" :disabled="editor.busy" @click="editor.open = false">{{ t('common.cancel') }}</button>
      <button class="btn primary" type="submit" form="scheduleForm" :disabled="editor.busy">{{ t('common.save') }}</button>
    </template>
  </Modal>

  <Teleport to="body">
    <template v-if="drawer.open && drawer.schedule">
      <div class="drawer-backdrop" @mousedown="closeDrawer" />
      <aside class="drawer" role="dialog" aria-modal="true">
        <div class="drawer-head">
          <div style="min-width: 0">
            <h2 class="truncate">{{ t('schedules.runsOf', { name: drawer.schedule.name }) }}</h2>
            <div class="xs muted mono">{{ drawer.schedule.kind }}</div>
          </div>
          <div class="btn-row">
            <button class="btn sm" :disabled="drawer.schedule.orphaned || drawer.schedule.running" @click="runNow(drawer.schedule)"><Play /> {{ t('schedules.runNow') }}</button>
            <button class="btn ghost icon" type="button" :aria-label="t('common.close')" @click="closeDrawer"><X /></button>
          </div>
        </div>
        <div class="drawer-body">
          <div v-if="drawer.loading" class="small muted">{{ t('common.loading') }}</div>
          <div v-else-if="!drawer.runs.length" class="small muted">{{ t('schedules.noRuns') }}</div>
          <div v-for="r in drawer.runs" :key="r.id" class="run-item" :class="{ open: drawer.expanded === r.id }">
            <div class="head" @click="drawer.expanded = drawer.expanded === r.id ? '' : r.id">
              <component :is="drawer.expanded === r.id ? ChevronDown : ChevronRight" width="16" height="16" class="muted" />
              <span class="badge" :class="stateClass(runState(r))"><span v-if="runState(r) === 'running'" class="spinner" style="width: 10px; height: 10px; border-width: 2px" /> {{ t(`schedules.state.${runState(r)}`) }}</span>
              <span class="small">{{ fmtDate(r.started, currentLocale()) }}</span>
              <span class="xs muted">{{ t(`schedules.trigger.${r.trigger}`) }} · {{ t('schedules.duration') }} {{ duration(r) }}</span>
              <span v-if="r.message" class="small grow truncate" :title="r.message">{{ r.message }}</span>
            </div>
            <pre v-if="drawer.expanded === r.id">{{ r.log?.length ? r.log.join('\n') : t('schedules.noLog') }}</pre>
          </div>
        </div>
      </aside>
    </template>
  </Teleport>
</template>
