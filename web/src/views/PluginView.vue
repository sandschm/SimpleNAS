<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { RouterLink, useRoute } from 'vue-router'
import { api, ApiError } from '@/api'
import { toast } from '@/composables/toast'
import { apiErrorText } from '@/i18n'
import { auth } from '@/store/auth'
import { plugins, type Plugin } from '@/store/plugins'
import { defaults, localize, prepareForSave, validate, type FieldSpec, type Values } from '@/lib/schemaForm'
import { pluginIcon } from '@/lib/pluginIcons'
import { NAV_STATES } from '@/lib/pluginNav'
import SchemaForm from '@/components/SchemaForm.vue'
import { Save, ArrowLeft, Puzzle, TriangleAlert, ExternalLink, CalendarClock, Settings2, Power, Info } from 'lucide-vue-next'

const { t, te, locale } = useI18n()
const route = useRoute()
const id = computed(() => String(route.params.id || ''))
const plugin = ref<Plugin | null>(null)
const notFound = ref(false)
const loading = ref(true)
const schema = ref<FieldSpec[]>([])
const values = ref<Values>({})
const serverErrors = ref<Record<string, string>>({})
const showAllErrors = ref(false)
const saving = ref(false)
const acting = ref(false)

const wantsSettings = computed(() => auth.isAdmin && !!plugin.value && (!!plugin.value.has_settings || plugin.value.ui?.mode === 'generic'))
const showSettings = computed(() => wantsSettings.value && schema.value.length > 0)
const showIframe = computed(() => plugin.value?.ui?.mode === 'iframe')
const running = computed(() => !!plugin.value?.enabled && NAV_STATES.includes(plugin.value.state))
const iframeSrc = computed(() => {
  const entry = (plugin.value?.ui?.entry || '').replace(/^\/+/, '')
  return `/plugins/${encodeURIComponent(id.value)}/${entry.startsWith('ui/') ? entry : 'ui/index.html'}`
})
const desc = computed(() => localize(plugin.value?.description, locale.value))

// ----- iframe sizing
// The plugin page is shown at its full height, so the browser window is the
// only thing that scrolls. Because "100vh" and "position: fixed" inside the
// frame then refer to the whole page, the visible part of the frame is
// published to it as CSS variables (--sn-viewport-top, --sn-viewport-height)
// for dialogs and toasts to position themselves.
const frame = ref<HTMLIFrameElement | null>(null)
const frameHeight = ref(480)
let frameObserver: ResizeObserver | null = null
// the host page's layout moves the frame too (cards above it load later)
const hostObserver = typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(() => publishViewport())

function publishViewport() {
  const el = frame.value
  const root = el?.contentDocument?.documentElement
  if (!el || !root) return
  const rect = el.getBoundingClientRect()
  const topbar = parseFloat(getComputedStyle(document.documentElement).getPropertyValue('--topbar-h')) || 0
  const top = Math.max(0, topbar - rect.top)
  const bottom = Math.min(rect.height, window.innerHeight - rect.top)
  root.style.setProperty('--sn-viewport-top', `${Math.round(top)}px`)
  root.style.setProperty('--sn-viewport-height', `${Math.max(240, Math.round(bottom - top))}px`)
}
function measureFrame() {
  const body = frame.value?.contentDocument?.body
  if (!body) return
  // the body, not the document: a document is never shorter than its frame
  const h = Math.ceil(body.getBoundingClientRect().height)
  if (h > 0 && h !== frameHeight.value) frameHeight.value = Math.max(h, 160)
  nextTick(publishViewport)
}
function onFrameLoad() {
  frameObserver?.disconnect()
  frameObserver = null
  const win = frame.value?.contentWindow as (Window & typeof globalThis) | null | undefined
  const body = frame.value?.contentDocument?.body
  if (!win || !body) return
  // the observer of the frame's own window: it fires reliably for its document
  frameObserver = new win.ResizeObserver(() => measureFrame())
  frameObserver.observe(body)
  measureFrame()
}
onMounted(() => {
  window.addEventListener('scroll', publishViewport, { passive: true })
  window.addEventListener('resize', publishViewport)
  hostObserver?.observe(document.body)
})
onUnmounted(() => {
  window.removeEventListener('scroll', publishViewport)
  window.removeEventListener('resize', publishViewport)
  hostObserver?.disconnect()
  frameObserver?.disconnect()
})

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
  return h === 'ok' ? 'success' : h === 'degraded' ? 'warn' : h === 'error' ? 'danger' : ''
}
function healthLabel(h: string) {
  const k = `plugins.health.${h}`
  return te(k) ? t(k) : h
}

async function load() {
  loading.value = true
  notFound.value = false
  plugin.value = null
  schema.value = []
  values.value = {}
  serverErrors.value = {}
  showAllErrors.value = false
  try {
    const r = await api.get<{ plugin: Plugin }>(`/plugins/${encodeURIComponent(id.value)}`)
    plugin.value = r.plugin
    if (wantsSettings.value) await loadSettings()
  } catch (e) {
    if ((e as ApiError).status === 404) notFound.value = true
    else toast.error(apiErrorText(e))
  } finally {
    loading.value = false
  }
}
async function loadSettings() {
  try {
    const s = await api.get<{ settings?: Values; schema?: FieldSpec[] }>(`/plugins/${encodeURIComponent(id.value)}/settings`)
    schema.value = s?.schema?.length ? s.schema : plugin.value?.settings || []
    values.value = { ...defaults(schema.value), ...(s?.settings || {}) }
  } catch (e) {
    if (auth.isAdmin) toast.error(apiErrorText(e))
  }
}
onMounted(load)
watch(id, () => { if (id.value) load() })

async function save() {
  showAllErrors.value = true
  serverErrors.value = {}
  if (Object.keys(validate(schema.value, values.value)).length) {
    toast.error(t('plugins.fixErrors'))
    return
  }
  saving.value = true
  try {
    const r = await api.put<{ settings?: Values; schema?: FieldSpec[] }>(`/plugins/${encodeURIComponent(id.value)}/settings`, {
      settings: prepareForSave(schema.value, values.value),
    })
    if (r?.schema?.length) schema.value = r.schema
    if (r?.settings) values.value = { ...defaults(schema.value), ...r.settings }
    showAllErrors.value = false
    toast.success(t('plugins.settingsSaved'))
  } catch (e) {
    const err = e as ApiError
    if (err?.code === 'invalid_settings' && err.data?.field) serverErrors.value = { [err.data.field]: err.message }
    toast.error(apiErrorText(e))
  } finally {
    saving.value = false
  }
}
async function enable() {
  acting.value = true
  try {
    const r = await api.post<{ plugin?: Plugin }>(`/plugins/${encodeURIComponent(id.value)}/enable`)
    if (r?.plugin) {
      plugin.value = r.plugin
      plugins.upsert(r.plugin)
    }
    toast.success(t('plugins.enabled', { name: plugin.value?.name || id.value }))
    setTimeout(() => { plugins.refresh().catch(() => {}); load() }, 1500)
  } catch (e) {
    toast.error(apiErrorText(e))
  } finally {
    acting.value = false
  }
}
</script>

<template>
  <div v-if="loading" class="muted small">{{ t('common.loading') }}</div>
  <div v-else-if="notFound || !plugin" class="card empty">
    <Puzzle />
    <div>{{ t('plugins.notFound') }}</div>
    <RouterLink v-if="auth.isAdmin" class="btn mt-2" to="/plugins"><ArrowLeft /> {{ t('plugins.backToList') }}</RouterLink>
  </div>
  <template v-else>
    <div class="card">
      <div class="card-head">
        <h2 class="flex-wrap">
          <component :is="pluginIcon(plugin.nav?.icon)" /> {{ plugin.name }}
          <span class="badge">{{ plugin.version }}</span>
          <span class="badge" :class="stateClass(plugin.state)">{{ stateLabel(plugin.state) }}</span>
          <span v-if="plugin.health && plugin.enabled" class="badge" :class="healthClass(plugin.health.status)">{{ healthLabel(plugin.health.status) }}</span>
        </h2>
        <div class="flex">
          <a v-if="plugin.homepage" class="btn sm ghost" :href="plugin.homepage" target="_blank" rel="noopener"><ExternalLink /> {{ t('plugins.homepage') }}</a>
          <RouterLink v-if="auth.isAdmin" class="btn sm ghost" to="/plugins"><ArrowLeft /> {{ t('plugins.backToList') }}</RouterLink>
        </div>
      </div>
      <p v-if="desc" class="small muted">{{ desc }}</p>
      <div v-if="plugin.health?.message && plugin.enabled" class="small mt-1" :class="{ 'danger-text': plugin.health.status === 'error', 'warn-text': plugin.health.status === 'degraded' }">{{ plugin.health.message }}</div>
      <div v-if="plugin.error" class="alert danger small mt-1"><TriangleAlert /><span>{{ plugin.error }}</span></div>
      <div v-if="plugin.requirements && !plugin.requirements.ok" class="alert warn small mt-1">
        <TriangleAlert />
        <div><div class="bold">{{ t('plugins.requirements') }}</div><div v-for="(pr, i) in plugin.requirements.problems || []" :key="i">{{ pr }}</div></div>
      </div>
      <div v-if="!plugin.enabled" class="alert info small mt-1">
        <Info /><span class="grow">{{ t('plugins.disabledHint') }}</span>
        <button v-if="auth.isAdmin" class="btn sm" :disabled="acting" @click="enable"><Power /> {{ t('plugins.enable') }}</button>
      </div>
    </div>

    <div v-if="showIframe" class="card pad-0" style="overflow: hidden">
      <iframe v-if="running" ref="frame" :src="iframeSrc" :title="plugin.name" sandbox="allow-scripts allow-same-origin allow-forms" scrolling="no"
        :style="{ display: 'block', width: '100%', border: 0, height: frameHeight + 'px' }" @load="onFrameLoad" />
      <div v-else class="alert warn small" style="margin: 1rem"><TriangleAlert /><span>{{ t('plugins.notRunning', { state: stateLabel(plugin.state) }) }}</span></div>
    </div>

    <div v-if="showSettings" class="card">
      <div class="card-head"><h2><Settings2 /> {{ t('plugins.settings') }}</h2></div>
      <form novalidate @submit.prevent="save">
        <SchemaForm v-model="values" :fields="schema" :errors="serverErrors" :show-all-errors="showAllErrors" :disabled="saving || !auth.isAdmin" />
        <div v-if="auth.isAdmin" class="btn-row mt-2"><button class="btn primary" type="submit" :disabled="saving"><Save /> {{ t('common.save') }}</button></div>
      </form>
    </div>
    <div v-else-if="!showIframe && !(plugin.jobs?.length)" class="card empty small">{{ t('plugins.noUi') }}</div>

    <div v-if="plugin.jobs?.length" class="card">
      <div class="card-head"><h2><CalendarClock /> {{ t('schedules.tasks') }}</h2></div>
      <p class="small muted">{{ t('schedules.hint') }}</p>
      <table class="tbl mt-1">
        <thead><tr><th>{{ t('schedules.kind') }}</th><th>{{ t('common.name') }}</th><th>{{ t('schedules.params') }}</th></tr></thead>
        <tbody>
          <tr v-for="j in plugin.jobs" :key="j.kind">
            <td class="mono small">{{ j.kind }}</td>
            <td>{{ localize(j.label, locale, j.kind) }}</td>
            <td>
              <div v-if="j.params?.length" class="chip-list">
                <span v-for="pm in j.params" :key="pm.key" class="badge" :title="pm.key">{{ localize(pm.label, locale, pm.key) }}<template v-if="pm.required"> *</template></span>
              </div>
              <span v-else class="xs muted">{{ t('schedules.noParams') }}</span>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
  </template>
</template>
