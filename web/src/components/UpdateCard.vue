<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { api } from '@/api'
import { toast } from '@/composables/toast'
import { confirmDialog } from '@/composables/confirm'
import { apiErrorText, currentLocale } from '@/i18n'
import { fmtDate } from '@/utils'
import {
  canInstall, canRollback, isBusy, isDoneApplied, isTerminal, needsUpgradeConfirm, phaseLabelKey, resultKind, type UpdateStatus, type UpdateView,
} from '@/lib/updateState'
import { RefreshCw, Download, Upload, TriangleAlert, CircleCheck, ExternalLink, History, RotateCw } from 'lucide-vue-next'

const { t } = useI18n()
const view = ref<UpdateView | null>(null)
const checking = ref(false)
const acting = ref(false)
/** We observed (or started) a run in this page session: show the result block even after the daemon restarted. */
const sawRun = ref(false)
const archive = ref<File | null>(null)
const sha = ref('')
const asUpgrade = ref(false)
const fileKey = ref(0)
let timer: ReturnType<typeof setTimeout> | null = null

const status = computed(() => view.value?.status || null)
const busy = computed(() => isBusy(status.value))
const upgrade = computed(() => !!view.value && needsUpgradeConfirm(view.value))
const showResult = computed(() => !!view.value && isTerminal(status.value) && !(isDoneApplied(view.value) && !sawRun.value))

async function load(silent = false) {
  try {
    if (silent && busy.value && view.value) {
      // install.sh restarts the daemon, which drops every session: while a run
      // is active we poll the public status so the result still arrives.
      const pub = await api.get<{ current: string; status: UpdateStatus }>('/public/update')
      view.value = { ...view.value, current: pub.current, status: pub.status }
    } else {
      view.value = await api.get('/system/update')
    }
  } catch (e) {
    // During the "restarting" phase the daemon is briefly away; keep polling quietly.
    if (!silent) toast.error(apiErrorText(e))
  }
  schedule()
}
function schedule() {
  if (timer) clearTimeout(timer)
  timer = null
  if (busy.value) {
    sawRun.value = true
    timer = setTimeout(() => load(true), 2000)
  }
}
onMounted(() => load())
onUnmounted(() => { if (timer) clearTimeout(timer) })

async function check() {
  checking.value = true
  try {
    await api.post('/system/update/check')
    await load()
    toast.success(t('update.checked'))
  } catch (e) {
    toast.error(apiErrorText(e))
  } finally {
    checking.value = false
  }
}
async function confirmUpgrade(version: string): Promise<boolean> {
  const r = await confirmDialog({
    title: t('update.upgradeConfirmTitle', { v: version }), message: t('update.upgradeConfirm', { v: version }), danger: true,
    confirmText: t('update.installUpgrade'), typeToConfirm: t('update.upgradeWord'),
  })
  return r.ok
}
async function install() {
  const v = view.value
  if (!v?.latest) return
  const asUpg = needsUpgradeConfirm(v)
  if (asUpg && !(await confirmUpgrade(v.latest.version))) return
  acting.value = true
  try {
    await api.post('/system/update/install', { version: v.latest.version, upgrade: asUpg })
    sawRun.value = true
    toast.info(t('update.started'))
    await load()
  } catch (e) {
    toast.error(apiErrorText(e))
  } finally {
    acting.value = false
  }
}
async function upload() {
  if (!archive.value) return
  if (asUpgrade.value && !(await confirmUpgrade(archive.value.name))) return
  const fd = new FormData()
  fd.append('package', archive.value)
  if (sha.value.trim()) fd.append('sha256', sha.value.trim())
  fd.append('upgrade', asUpgrade.value ? 'true' : 'false')
  acting.value = true
  try {
    await api.post('/system/update/upload', fd)
    sawRun.value = true
    archive.value = null
    sha.value = ''
    fileKey.value++
    toast.info(t('update.started'))
    await load()
  } catch (e) {
    toast.error(apiErrorText(e))
  } finally {
    acting.value = false
  }
}
async function rollback() {
  const r = await confirmDialog({ title: t('update.rollback'), message: t('update.rollbackConfirm'), danger: true, confirmText: t('update.rollback') })
  if (!r.ok) return
  acting.value = true
  try {
    await api.post('/system/update/rollback')
    sawRun.value = true
    toast.info(t('update.rollbackStarted'))
    await load()
  } catch (e) {
    toast.error(apiErrorText(e))
  } finally {
    acting.value = false
  }
}
function reload() {
  location.reload()
}
function resultTitle(): string {
  const s = status.value
  if (!s) return ''
  if (s.phase === 'done') return t('update.done', { from: s.from || '?', to: s.to || '?' })
  if (s.phase === 'failed') return t('update.failed')
  if (s.phase === 'rolled_back') return t('update.rolledBack')
  return t('update.upgradeRequired')
}
</script>

<template>
  <div class="card">
    <div class="card-head">
      <h2><Download /> {{ t('update.title') }}</h2>
      <button class="btn sm ghost" :disabled="checking || busy" @click="check"><RefreshCw /> {{ t('update.check') }}</button>
    </div>
    <div v-if="!view" class="muted small">{{ t('common.loading') }}</div>
    <template v-else>
      <dl class="kv">
        <dt>{{ t('update.current') }}</dt><dd><span class="bold">{{ view.current }}</span> <span v-if="view.arch" class="badge">{{ view.arch }}</span></dd>
        <dt>{{ t('update.source') }}</dt>
        <dd>
          {{ view.source || '–' }}<template v-if="view.channel"> · {{ t('update.channel') }}: {{ view.channel }}</template>
          <div v-if="view.repo" class="xs muted mono">{{ view.repo }}</div>
        </dd>
        <dt>{{ t('update.lastCheck') }}</dt>
        <dd>
          {{ view.checked_at ? fmtDate(view.checked_at, currentLocale()) : t('update.never') }}
          <div v-if="view.check_error" class="danger-text small">{{ t('update.checkError', { msg: view.check_error }) }}</div>
        </dd>
        <dt>{{ t('update.autoCheck') }}</dt><dd>{{ view.check ? t('common.enabled') : t('common.disabled') }}</dd>
        <dt>{{ t('update.autoInstall') }}</dt><dd>{{ view.auto_install ? t('common.enabled') : t('common.disabled') }}</dd>
      </dl>

      <div v-if="busy && status" class="alert info mt-2" style="flex-direction: column; align-items: stretch; gap: 0.3rem">
        <div class="flex">
          <span class="spinner" />
          <span class="bold">{{ t(phaseLabelKey(status.phase)) }}</span>
          <span v-if="status.from || status.to" class="small">{{ status.from }} → {{ status.to }}</span>
        </div>
        <div v-if="status.message" class="small">{{ status.message }}</div>
        <div class="xs">{{ t('update.busyHint') }}</div>
      </div>
      <div v-else-if="showResult && status" class="alert mt-2" :class="resultKind(status) || 'info'">
        <CircleCheck v-if="status.phase === 'done'" /><TriangleAlert v-else />
        <div class="grow">
          <div class="bold">{{ resultTitle() }}</div>
          <div v-if="status.message" class="small">{{ status.message }}</div>
          <div v-if="status.phase === 'done'" class="small">{{ t('update.doneHint') }}</div>
          <div v-if="status.log && status.phase !== 'done'" class="xs mt-1">{{ t('update.logPath') }}: <code>{{ status.log }}</code></div>
        </div>
        <button v-if="status.phase === 'done'" class="btn sm primary" @click="reload"><RotateCw /> {{ t('update.reload') }}</button>
      </div>
      <div v-else-if="status && status.phase === 'done' && status.from && status.to" class="xs muted mt-1">
        {{ t('update.lastRun', { from: status.from, to: status.to }) }}<template v-if="status.updated"> · {{ fmtDate(status.updated, currentLocale()) }}</template>
      </div>

      <div v-if="view.available && view.latest" class="mt-2" style="border: 1px solid var(--border); border-radius: var(--radius-sm); padding: 0.8rem 0.95rem">
        <div class="flex between flex-wrap">
          <div class="flex">
            <span class="bold">{{ t('update.available', { v: view.latest.version }) }}</span>
            <span class="badge" :class="upgrade ? 'danger' : 'accent'">{{ upgrade ? t('update.kindUpgrade') : t('update.kindUpdate') }}</span>
          </div>
          <span v-if="view.latest.published" class="small muted">{{ t('update.published') }}: {{ fmtDate(view.latest.published, currentLocale()) }}</span>
        </div>
        <div v-if="upgrade" class="alert warn small mt-1"><TriangleAlert /><span>{{ t('update.upgradeHint') }}</span></div>
        <div v-if="view.latest.notes" class="mt-1">
          <div class="label mb-1">{{ t('update.notes') }}</div>
          <pre class="xs" style="max-height: 220px">{{ view.latest.notes }}</pre>
        </div>
        <div v-if="view.latest.asset" class="xs muted mt-1">{{ t('update.asset') }}: <span class="mono">{{ view.latest.asset }}</span></div>
        <div class="btn-row mt-2">
          <button class="btn" :class="upgrade ? 'danger' : 'primary'" :disabled="!canInstall(view) || acting" @click="install">
            <Download /> {{ upgrade ? t('update.installUpgrade') : t('update.install') }}
          </button>
          <a v-if="view.latest.url" class="btn" :href="view.latest.url" target="_blank" rel="noopener"><ExternalLink /> {{ t('update.releasePage') }}</a>
        </div>
      </div>
      <div v-else-if="!busy && !view.check_error" class="alert success small mt-2"><CircleCheck /><span>{{ t('update.upToDate') }}</span></div>

      <hr />
      <div class="label mb-1">{{ t('update.upload') }}</div>
      <p class="small muted">{{ t('update.uploadHint') }}</p>
      <div class="form-grid mt-1">
        <div class="field"><label>{{ t('update.archive') }}</label><input :key="fileKey" type="file" accept=".tar.gz,.tgz,application/gzip,application/x-gzip" :disabled="busy" @change="(e: any) => (archive = e.target.files[0] || null)" /></div>
        <div class="field"><label>{{ t('update.sha256') }}</label><input v-model="sha" type="text" class="mono" maxlength="64" spellcheck="false" :disabled="busy" /></div>
      </div>
      <label class="check mt-1"><input v-model="asUpgrade" type="checkbox" :disabled="busy" /> {{ t('update.asUpgrade') }}</label>
      <div class="btn-row mt-2">
        <button class="btn" :class="{ danger: asUpgrade }" :disabled="!archive || busy || acting" @click="upload"><Upload /> {{ t('common.upload') }}</button>
        <button v-if="view.rollback_available" class="btn" :disabled="!canRollback(view) || acting" @click="rollback"><History /> {{ t('update.rollback') }}</button>
      </div>
    </template>
  </div>
</template>
