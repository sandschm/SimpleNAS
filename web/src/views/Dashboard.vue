<script setup lang="ts">
import { onMounted, onUnmounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'
import { api } from '@/api'
import { fmtBytes, fmtRate, fmtDuration, pct } from '@/utils'
import { currentLocale } from '@/i18n'
import { localize, type LocalizedText } from '@/lib/schemaForm'
import { pluginIcon } from '@/lib/pluginIcons'
import Ring from '@/components/ui/Ring.vue'
import UsbWizard from '@/components/UsbWizard.vue'
import { Cpu, MemoryStick, Thermometer, Clock, HardDrive, Activity, Share2, Users, Container, Usb, Plus, Info, Network } from 'lucide-vue-next'

/** A plugin's tile for this page (GET /api/v1/plugins/dashboard). */
interface PluginTile {
  plugin: string
  name: string
  nav?: { label?: LocalizedText; icon?: string | null } | null
  status?: 'ok' | 'degraded' | 'error' | ''
  message?: LocalizedText
  items: { label?: LocalizedText; value?: LocalizedText; detail?: LocalizedText; status?: 'ok' | 'warn' | 'error' | ''; icon?: string }[]
}

const { t, locale } = useI18n()
const router = useRouter()
const stats = ref<any>(null)
const info = ref<any>(null)
const overview = ref<any>(null)
const tiles = ref<PluginTile[]>([])
const wizard = ref(false)
let timer: any
let timer2: any

async function loadStats() {
  try { stats.value = await api.get('/system/stats') } catch { /* ignore */ }
}
async function loadOverview() {
  try { overview.value = await api.get('/system/overview') } catch { /* ignore */ }
}
async function loadTiles() {
  try { tiles.value = (await api.get<{ tiles: PluginTile[] }>('/plugins/dashboard')).tiles || [] } catch { /* plugins are optional here */ }
}
onMounted(async () => {
  try { info.value = await api.get('/system/info') } catch { /* ignore */ }
  await Promise.all([loadStats(), loadOverview(), loadTiles()])
  timer = setInterval(loadStats, 3000)
  timer2 = setInterval(() => { loadOverview(); loadTiles() }, 15000)
})
onUnmounted(() => { clearInterval(timer); clearInterval(timer2) })

const serviceLabels: Record<string, string> = { slapd: 'LDAP', sssd: 'SSSD', smbd: 'SMB', nmbd: 'NetBIOS', 'nfs-server': 'NFS', docker: 'Docker', 'avahi-daemon': 'mDNS', wsdd: 'WSD' }
const memPct = () => pct(stats.value?.mem_used, stats.value?.mem_total)

/** Gradient of an item's icon box by its status (default: the accent blue). */
function itemColors(status?: string): string {
  if (status === 'ok') return '--c1: #34d399; --c2: #059669'
  if (status === 'warn') return '--c1: #fb923c; --c2: #ea580c'
  if (status === 'error') return '--c1: #f87171; --c2: #dc2626'
  return '--c1: #60a5fa; --c2: #2563eb'
}
function tileBadge(status?: string): string {
  return status === 'ok' ? 'success' : status === 'degraded' ? 'warn' : status === 'error' ? 'danger' : ''
}
</script>

<template>
  <div class="grid grid-4">
    <div class="card tile">
      <Ring :value="stats?.cpu_percent || 0" />
      <div><div class="lbl">{{ t('dashboard.cpu') }}</div><div class="val">{{ stats ? stats.cpu_percent.toFixed(1) : "–" }}%</div>
        <div class="xs muted">{{ t('dashboard.load') }} {{ stats?.load?.map((x: number) => x.toFixed(2)).join(' · ') }}</div></div>
    </div>
    <div class="card tile">
      <Ring :value="memPct()" />
      <div><div class="lbl">{{ t('dashboard.memory') }}</div><div class="val">{{ fmtBytes(stats?.mem_used) }}</div>
        <div class="xs muted">/ {{ fmtBytes(stats?.mem_total) }}</div></div>
    </div>
    <div class="card tile">
      <div class="ico" style="--c1: #fb923c; --c2: #ea580c"><Thermometer /></div>
      <div><div class="lbl">{{ t('dashboard.temperature') }}</div><div class="val">{{ stats?.temp_c ? stats.temp_c.toFixed(1) + ' °C' : '–' }}</div>
        <div class="xs muted">{{ info?.model }}</div></div>
    </div>
    <div class="card tile">
      <div class="ico" style="--c1: #34d399; --c2: #059669"><Clock /></div>
      <div><div class="lbl">{{ t('dashboard.uptime') }}</div><div class="val" style="font-size: 1.1rem">{{ fmtDuration(stats?.uptime, currentLocale()) }}</div>
        <div class="xs muted">{{ t('dashboard.rx') }} {{ fmtRate(stats?.net_rx_rate) }} · {{ t('dashboard.tx') }} {{ fmtRate(stats?.net_tx_rate) }}</div></div>
    </div>
  </div>

  <div class="grid grid-2">
    <div class="card">
      <div class="card-head"><h2><HardDrive /> {{ t('dashboard.storage') }}</h2><button class="btn sm ghost" @click="router.push('/storage')">{{ t('nav.storage') }} →</button></div>
      <div class="col" style="gap: 0.8rem">
        <div v-if="stats">
          <div class="flex between small"><span class="bold">{{ t('dashboard.rootFs') }}</span><span class="muted">{{ fmtBytes(stats.root_used) }} / {{ fmtBytes(stats.root_total) }}</span></div>
          <div class="bar mt-1" :class="{ warn: pct(stats.root_used, stats.root_total) > 80, danger: pct(stats.root_used, stats.root_total) > 92 }"><span :style="{ width: pct(stats.root_used, stats.root_total) + '%' }" /></div>
        </div>
        <div v-for="m in overview?.mounts || []" :key="m.id">
          <div class="flex between small">
            <span class="bold flex"><Usb v-if="m.kind === 'disk'" width="14" height="14" /><Network v-else width="14" height="14" /> {{ m.name }} <span class="badge xs">{{ m.fstype }}</span></span>
            <span class="muted">{{ m.mounted ? fmtBytes(m.used) + ' / ' + fmtBytes(m.total) : t('dashboard.notMounted') }}</span>
          </div>
          <div class="bar mt-1" :class="{ warn: pct(m.used, m.total) > 80, danger: pct(m.used, m.total) > 92 }"><span :style="{ width: pct(m.used, m.total) + '%' }" /></div>
        </div>
        <div v-if="overview && !overview.mounts?.length" class="muted small">{{ t('storage.noMounts') }}</div>
      </div>
    </div>

    <div class="card">
      <div class="card-head"><h2><Activity /> {{ t('dashboard.services') }}</h2></div>
      <div v-if="overview?.ldap_ok === false" class="alert danger mb-2"><Info /><span>{{ t('dashboard.ldapDown') }}: {{ overview.ldap_error }}</span></div>
      <div class="chip-list">
        <span v-for="(state, name) in overview?.services || {}" :key="name" class="badge" :class="state === 'active' ? 'success' : state === 'inactive' || state === 'failed' ? 'danger' : ''">
          <span class="dot" :class="state === 'active' ? 'on' : 'off'" /> {{ serviceLabels[name as string] || name }}
        </span>
      </div>
      <div class="grid grid-3 mt-3">
        <div class="tile" style="cursor: pointer" @click="router.push('/shares')"><div class="ico" style="--c1: #a78bfa; --c2: #7c3aed"><Share2 /></div><div><div class="val">{{ overview?.shares ?? '–' }}</div><div class="lbl">{{ t('dashboard.shares') }}</div></div></div>
        <div class="tile" style="cursor: pointer" @click="router.push('/users')"><div class="ico" style="--c1: #f472b6; --c2: #db2777"><Users /></div><div><div class="val">{{ overview?.users ?? '–' }}</div><div class="lbl">{{ t('dashboard.users') }}</div></div></div>
        <div class="tile" style="cursor: pointer" @click="router.push('/docker')"><div class="ico" style="--c1: #38bdf8; --c2: #0284c7"><Container /></div><div><div class="val">{{ overview?.containers_running ?? 0 }}<span class="muted small"> / {{ overview?.containers ?? 0 }}</span></div><div class="lbl">{{ t('dashboard.containers') }}</div></div></div>
      </div>
      <div class="small muted mt-2" v-if="overview?.samba">{{ t('dashboard.sambaSessions', { n: overview.samba.sessions }) }}</div>
    </div>
  </div>

  <div v-for="tl in tiles" :key="tl.plugin" class="card">
    <div class="card-head">
      <h2 class="flex-wrap">
        <component :is="pluginIcon(tl.nav?.icon)" /> {{ localize(tl.nav?.label, locale, tl.name) }}
        <span v-if="tl.status" class="badge" :class="tileBadge(tl.status)">{{ t(`plugins.health.${tl.status}`) }}</span>
      </h2>
      <button class="btn sm ghost" @click="router.push('/plugins/' + tl.plugin)">{{ t('dashboard.open') }} →</button>
    </div>
    <div v-if="localize(tl.message, locale)" class="small mb-2" :class="{ 'danger-text': tl.status === 'error', 'warn-text': tl.status === 'degraded', muted: tl.status === 'ok' || !tl.status }">{{ localize(tl.message, locale) }}</div>
    <div class="plugin-items">
      <div v-for="(it, i) in tl.items" :key="i" class="tile">
        <div class="ico" :style="itemColors(it.status)"><component :is="pluginIcon(it.icon)" /></div>
        <div style="min-width: 0">
          <div class="val truncate" style="font-size: 1.15rem" :title="localize(it.value, locale)">{{ localize(it.value, locale, '–') }}</div>
          <div class="lbl">{{ localize(it.label, locale) }}</div>
          <div v-if="localize(it.detail, locale)" class="xs muted">{{ localize(it.detail, locale) }}</div>
        </div>
      </div>
    </div>
  </div>

  <div class="grid grid-2">
    <div class="card">
      <div class="card-head"><h2><Plus /> {{ t('dashboard.quick') }}</h2></div>
      <div class="btn-row">
        <button class="btn primary" @click="wizard = true"><Usb /> {{ t('dashboard.usbWizard') }}</button>
        <button class="btn" @click="router.push({ path: '/shares', query: { new: '1' } })"><Share2 /> {{ t('dashboard.newShare') }}</button>
        <button class="btn" @click="router.push({ path: '/users', query: { new: '1' } })"><Users /> {{ t('dashboard.newUser') }}</button>
      </div>
      <p class="small muted mt-2" v-if="overview">{{ t('dashboard.usbDisks') }}: {{ overview.usb_disks ?? 0 }}</p>
    </div>
    <div class="card">
      <div class="card-head"><h2><Info /> {{ t('dashboard.systemInfo') }}</h2></div>
      <dl class="kv" v-if="info">
        <dt>{{ t('dashboard.hostname') }}</dt><dd>{{ info.hostname }}</dd>
        <dt>{{ t('dashboard.model') }}</dt><dd>{{ info.model || '–' }}</dd>
        <dt>{{ t('dashboard.os') }}</dt><dd>{{ info.os }}</dd>
        <dt>{{ t('dashboard.kernel') }}</dt><dd>{{ info.kernel }} ({{ info.arch }})</dd>
        <dt>{{ t('dashboard.addresses') }}</dt><dd>{{ info.ips?.join(', ') }}</dd>
        <dt>{{ t('common.version') }}</dt><dd>{{ info.version }}</dd>
      </dl>
    </div>
  </div>
  <UsbWizard v-if="wizard" @close="wizard = false" @done="wizard = false; loadOverview()" />
</template>

<style scoped>
/* all figures of a plugin tile in one row where there is room */
.plugin-items { display: grid; gap: 1rem; grid-template-columns: repeat(auto-fit, minmax(170px, 1fr)); }
</style>
