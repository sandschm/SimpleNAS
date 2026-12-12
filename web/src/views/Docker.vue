<script setup lang="ts">
import { onMounted, onUnmounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { api } from '@/api'
import { toast } from '@/composables/toast'
import { apiErrorText } from '@/i18n'
import Modal from '@/components/ui/Modal.vue'
import { Container, Play, Square, RotateCw, FileText, RefreshCw, TriangleAlert, Layers } from 'lucide-vue-next'

const { t } = useI18n()
const info = ref<any>(null)
const data = ref<any>({ available: true, projects: [] })
const logs = ref<{ open: boolean; name: string; text: string }>({ open: false, name: '', text: '' })
const settings = ref<any>(null)
let timer: any

async function load() {
  try {
    ;[info.value, data.value] = await Promise.all([api.get('/docker/info'), api.get('/docker/containers')])
  } catch (e) { toast.error(apiErrorText(e)) }
}
onMounted(async () => { load(); timer = setInterval(load, 10000); try { settings.value = await api.get('/settings') } catch { /* ignore */ } })
onUnmounted(() => clearInterval(timer))
async function action(c: any, a: string) {
  try { await api.post(`/docker/containers/${c.id}/${a}`); toast.success(t('docker.actionDone', { action: a })); await load() } catch (e) { toast.error(apiErrorText(e)) }
}
async function showLogs(c: any) {
  try { const r = await api.get(`/docker/containers/${c.id}/logs?tail=300`); logs.value = { open: true, name: c.name, text: r.logs || '' } } catch (e) { toast.error(apiErrorText(e)) }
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
    <div class="flex between" style="padding: 0.8rem 1rem; border-bottom: 1px solid var(--border)">
      <h2 class="flex"><Layers v-if="p.name" width="18" height="18" style="color: var(--accent)" /><Container v-else width="18" height="18" style="color: var(--accent)" /> {{ p.name ? t('docker.project') + ': ' + p.name : t('docker.standalone') }}</h2>
      <span class="badge" :class="p.running ? 'success' : ''">{{ p.running }} / {{ p.containers.length }} {{ t('docker.running') }}</span>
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
</template>
