<script setup lang="ts">
import { onMounted, reactive, ref, computed, watch } from 'vue'
import { useRoute } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { api } from '@/api'
import { toast } from '@/composables/toast'
import { confirmDialog } from '@/composables/confirm'
import { apiErrorText, currentLocale } from '@/i18n'
import { fmtDate, fmtBytes } from '@/utils'
import ToggleRow from '@/components/ui/ToggleRow.vue'
import UpdateCard from '@/components/UpdateCard.vue'
import { Save, RefreshCw, Download, Upload, Power, RotateCw, ShieldCheck, TriangleAlert, Play, Square, Info, Monitor, Apple, Laptop, FolderOpen, KeyRound, Archive, Plus, Trash2 } from 'lucide-vue-next'

const { t } = useI18n()
const route = useRoute()
type Tab = 'general' | 'web' | 'services' | 'clients' | 'system' | 'update'
const tabs: Tab[] = ['general', 'web', 'services', 'clients', 'system', 'update']
const initialTab = tabs.find((x) => x === route.query.tab) || 'general'
const tab = ref<Tab>(initialTab)
const s = ref<any>(null)
const info = ref<any>(null)
const tls = ref<any>(null)
const services = ref<any[]>([])
const restartRequired = ref(false)
const busy = ref(false)
const homes = reactive({ base: '', move: true })
const la = reactive({ enabled: true, username: 'admin', password: '' })
const certFile = ref<File | null>(null)
const keyFile = ref<File | null>(null)
const backups = ref<any[]>([])
const backupReason = ref('')
const backupBusy = ref(false)

async function load() {
  try {
    ;[s.value, info.value] = await Promise.all([api.get('/settings'), api.get('/system/info')])
    homes.base = s.value.ldap.home_base
    la.enabled = s.value.local_admin.enabled
    la.username = s.value.local_admin.username
  } catch (e) { toast.error(apiErrorText(e)) }
}
async function loadTls() { try { tls.value = await api.get('/settings/tls') } catch (e) { toast.error(apiErrorText(e)) } }
async function loadServices() { try { services.value = await api.get('/system/services') } catch (e) { toast.error(apiErrorText(e)) } }
onMounted(async () => { await load(); loadTls(); loadServices(); if (tab.value === 'update') loadBackups() })
watch(tab, (x) => { if (x === 'update') loadBackups() })

async function loadBackups() { try { backups.value = (await api.get('/system/backups')).backups || [] } catch (e) { toast.error(apiErrorText(e)) } }
async function createBackup() {
  backupBusy.value = true
  try { await api.post('/system/backups', backupReason.value.trim() ? { reason: backupReason.value.trim() } : {}); backupReason.value = ''; toast.success(t('backups.created')); await loadBackups() } catch (e) { toast.error(apiErrorText(e)) } finally { backupBusy.value = false }
}
async function deleteBackup(b: any) {
  const r = await confirmDialog({ title: t('common.delete'), message: t('backups.deleteConfirm', { name: b.name }), danger: true, confirmText: t('common.delete') })
  if (!r.ok) return
  try { await api.del(`/system/backups/${encodeURIComponent(b.name)}`); toast.success(t('backups.deleted')); await loadBackups() } catch (e) { toast.error(apiErrorText(e)) }
}

async function save(part: any) {
  busy.value = true
  try {
    const r = await api.put('/settings', part)
    s.value = r.settings
    if (r.restart_required) restartRequired.value = true
    toast.success(t('common.saved'))
  } catch (e) { toast.error(apiErrorText(e)) } finally { busy.value = false }
}
async function saveHomes() {
  const r = await confirmDialog({ title: t('settings.homes'), message: `${t('settings.homeBase')}: ${homes.base}` + (homes.move ? '\n' + t('settings.moveHomes') : ''), confirmText: t('common.save') })
  if (!r.ok) return
  busy.value = true
  try { await api.post('/settings/homes', { home_base: homes.base, move: homes.move }); toast.success(t('settings.homesChanged')); await load() } catch (e) { toast.error(apiErrorText(e)) } finally { busy.value = false }
}
async function saveLocalAdmin() {
  busy.value = true
  try { await api.put('/settings/local-admin', { enabled: la.enabled, username: la.username, password: la.password }); la.password = ''; toast.success(t('common.saved')); await load() } catch (e) { toast.error(apiErrorText(e)) } finally { busy.value = false }
}
async function regenerate() {
  const r = await confirmDialog({ title: t('settings.regenerate'), message: t('settings.tls'), confirmText: t('common.ok') })
  if (!r.ok) return
  try { await api.post('/settings/tls/regenerate'); toast.success(t('settings.regenerated')); await loadTls() } catch (e) { toast.error(apiErrorText(e)) }
}
async function uploadCert() {
  if (!certFile.value || !keyFile.value) return
  const fd = new FormData()
  fd.append('cert', certFile.value)
  fd.append('key', keyFile.value)
  try { await api.post('/settings/tls/upload', fd); toast.success(t('settings.uploaded')); await loadTls() } catch (e) { toast.error(apiErrorText(e)) }
}
async function svc(name: string, action: string) {
  try { await api.post(`/system/services/${name}/${action}`); await loadServices() } catch (e) { toast.error(apiErrorText(e)) }
}
async function power(action: 'reboot' | 'shutdown' | 'restart-service') {
  if (action !== 'restart-service') {
    const r = await confirmDialog({ title: t(action === 'reboot' ? 'settings.reboot' : 'settings.shutdown'), message: t(action === 'reboot' ? 'settings.rebootConfirm' : 'settings.shutdownConfirm'), danger: true, confirmText: t(action === 'reboot' ? 'settings.reboot' : 'settings.shutdown') })
    if (!r.ok) return
  }
  try {
    await api.post(`/system/power/${action}`)
    if (action === 'restart-service') { toast.info(t('common.restarting')); setTimeout(() => location.reload(), 4000) }
  } catch (e) { toast.error(apiErrorText(e)) }
}
const host = () => (info.value?.hostname || 'nas').split('.')[0] + '.local'
// Connection examples for the clients tab; placeholders are translated.
const ex = computed(() => {
  const h = host(), sh = t('settings.phShare'), us = t('settings.phUser')
  return {
    win: `\\\\${h}\\${sh}`,
    smb: `smb://${h}/${sh}`,
    cifs: `sudo mount -t cifs //${h}/${sh} /mnt/nas -o username=${us},uid=$(id -u),gid=$(id -g)`,
    nfs: `sudo mount -t nfs ${h}:/srv/data/${sh} /mnt/nas`,
  }
})
</script>

<template>
  <div class="tabs">
    <button :class="{ active: tab === 'general' }" @click="tab = 'general'">{{ t('settings.tabGeneral') }}</button>
    <button :class="{ active: tab === 'web' }" @click="tab = 'web'">{{ t('settings.tabWeb') }}</button>
    <button :class="{ active: tab === 'services' }" @click="tab = 'services'">{{ t('settings.tabServices') }}</button>
    <button :class="{ active: tab === 'clients' }" @click="tab = 'clients'">{{ t('settings.tabClients') }}</button>
    <button :class="{ active: tab === 'system' }" @click="tab = 'system'">{{ t('settings.tabSystem') }}</button>
    <button :class="{ active: tab === 'update' }" @click="tab = 'update'">{{ t('settings.tabUpdate') }}</button>
  </div>
  <div v-if="restartRequired" class="alert warn"><TriangleAlert /><span class="grow">{{ t('common.restartRequired') }}</span><button class="btn sm" @click="power('restart-service')"><RotateCw /> {{ t('common.restartNow') }}</button></div>

  <template v-if="s && tab === 'general'">
    <div class="grid grid-2">
      <div class="card">
        <div class="card-head"><h2>{{ t('settings.samba') }}</h2></div>
        <div class="form-grid">
          <div class="field"><label>{{ t('settings.workgroup') }}</label><input v-model="s.samba.workgroup" type="text" maxlength="15" /></div>
          <div class="field"><label>{{ t('settings.netbios') }}</label><input v-model="s.samba.netbios_name" type="text" disabled /><span class="hint">{{ t('settings.netbiosHint') }}</span></div>
          <div class="field span-2"><label>{{ t('settings.serverString') }}</label><input v-model="s.samba.server_string" type="text" /></div>
        </div>
        <ToggleRow v-model="s.samba.homes_share" :title="t('settings.homesShare', { host: host() })" />
        <div class="btn-row mt-2"><button class="btn primary" :disabled="busy" @click="save({ samba: s.samba })"><Save /> {{ t('common.save') }}</button></div>
      </div>
      <div class="card">
        <div class="card-head"><h2>{{ t('settings.nfs') }} & {{ t('settings.session') }}</h2></div>
        <div class="field"><label>{{ t('settings.defaultClients') }}</label><input v-model="s.nfs.default_clients" type="text" placeholder="192.168.1.0/24" /><span class="hint">{{ t('settings.defaultClientsHint') }}</span></div>
        <div class="field mt-2"><label>{{ t('settings.ttl') }}</label><input v-model.number="s.session.ttl_hours" type="number" min="1" max="720" /></div>
        <div class="btn-row mt-2"><button class="btn primary" :disabled="busy" @click="save({ nfs: s.nfs, session: s.session })"><Save /> {{ t('common.save') }}</button></div>
      </div>
      <div class="card">
        <div class="card-head"><h2>{{ t('settings.homes') }}</h2></div>
        <div class="field"><label>{{ t('settings.homeBase') }}</label><input v-model="homes.base" type="text" class="mono" /><span class="hint">{{ t('settings.homeBaseHint') }}</span></div>
        <label class="check mt-2"><input v-model="homes.move" type="checkbox" /> {{ t('settings.moveHomes') }}</label>
        <div class="btn-row mt-2"><button class="btn primary" :disabled="busy || homes.base === s.ldap.home_base" @click="saveHomes"><Save /> {{ t('common.save') }}</button></div>
      </div>
      <div class="card">
        <div class="card-head"><h2>{{ t('settings.ldap') }}</h2></div>
        <dl class="kv">
          <dt>{{ t('settings.uri') }}</dt><dd class="mono">{{ s.ldap.uri }}</dd>
          <dt>{{ t('settings.baseDn') }}</dt><dd class="mono">{{ s.ldap.base_dn }}</dd>
          <dt>{{ t('settings.groupsInfo') }}</dt><dd><div class="chip-list"><span class="badge">{{ s.ldap.users_group }}</span><span class="badge accent">{{ s.ldap.admin_group }}</span><span class="badge warn">{{ s.ldap.sudo_group }}</span><span class="badge">{{ s.ldap.docker_group }}</span></div></dd>
          <dt>{{ t('storage.mounts') }}</dt><dd class="mono">{{ s.storage.mount_base }}</dd>
        </dl>
      </div>
    </div>
  </template>

  <template v-else-if="s && tab === 'web'">
    <div class="grid grid-2">
      <div class="card">
        <div class="card-head"><h2>{{ t('settings.web') }}</h2></div>
        <ToggleRow v-model="s.https.enabled" :title="t('settings.https')" />
        <div class="field mb-2" style="max-width: 200px"><label>{{ t('settings.https') }} {{ t('settings.port') }}</label><input v-model.number="s.https.port" type="number" min="1" max="65535" :disabled="!s.https.enabled" /></div>
        <ToggleRow v-model="s.http.enabled" :title="t('settings.http')" />
        <div class="field mb-2" style="max-width: 200px"><label>{{ t('settings.http') }} {{ t('settings.port') }}</label><input v-model.number="s.http.port" type="number" min="1" max="65535" :disabled="!s.http.enabled" /></div>
        <ToggleRow v-model="s.http.redirect_https" :title="t('settings.redirect')" :disabled="!s.http.enabled || !s.https.enabled" />
        <div class="btn-row mt-2"><button class="btn primary" :disabled="busy" @click="save({ http: s.http, https: s.https })"><Save /> {{ t('common.save') }}</button></div>
      </div>
      <div class="card">
        <div class="card-head"><h2><ShieldCheck /> {{ t('settings.tls') }}</h2><button class="btn sm ghost" @click="loadTls"><RefreshCw /></button></div>
        <dl class="kv" v-if="tls?.server">
          <dt>{{ t('settings.subject') }}</dt><dd>{{ tls.server.subject }}</dd>
          <dt>{{ t('settings.issuer') }}</dt><dd>{{ tls.server.issuer }} <span v-if="tls.server.own_ca" class="badge accent">{{ t('settings.ownCa') }}</span></dd>
          <dt>{{ t('settings.validUntil') }}</dt><dd>{{ fmtDate(tls.server.not_after, currentLocale()) }}</dd>
          <dt>{{ t('settings.hosts') }}</dt><dd><div class="chip-list"><span v-for="h in [...tls.server.dns_names, ...tls.server.ips]" :key="h" class="badge">{{ h }}</span></div></dd>
        </dl>
        <div class="btn-row mt-2">
          <button class="btn" @click="regenerate"><RefreshCw /> {{ t('settings.regenerate') }}</button>
          <a class="btn" :href="api.url('/public/ca.crt')"><Download /> {{ t('settings.downloadCa') }}</a>
        </div>
        <p class="small muted mt-2">{{ t('settings.caHint') }}</p>
        <hr />
        <div class="label mb-1">{{ t('settings.uploadCert') }}</div>
        <div class="form-grid">
          <div class="field"><label>{{ t('settings.certFile') }}</label><input type="file" accept=".crt,.pem,.cer" @change="(e: any) => (certFile = e.target.files[0] || null)" /></div>
          <div class="field"><label>{{ t('settings.keyFile') }}</label><input type="file" accept=".key,.pem" @change="(e: any) => (keyFile = e.target.files[0] || null)" /></div>
        </div>
        <div class="btn-row mt-2"><button class="btn" :disabled="!certFile || !keyFile" @click="uploadCert"><Upload /> {{ t('common.upload') }}</button></div>
      </div>
    </div>
  </template>

  <template v-else-if="tab === 'services'">
    <div class="card pad-0">
      <div style="padding: 0.8rem 1rem" class="flex between"><span class="small muted">{{ t('settings.serviceHint') }}</span><button class="btn sm ghost" @click="loadServices"><RefreshCw /></button></div>
      <table class="tbl">
        <thead><tr><th>{{ t('settings.services') }}</th><th>{{ t('common.description') }}</th><th>{{ t('common.status') }}</th><th></th></tr></thead>
        <tbody>
          <tr v-for="x in services" :key="x.name">
            <td><span class="bold mono">{{ x.name }}</span> <span v-if="x.core" class="badge accent">{{ t('settings.core') }}</span></td>
            <td class="small muted">{{ x.description }}</td>
            <td><span v-if="!x.exists" class="badge">–</span><span v-else class="badge" :class="x.active === 'active' ? 'success' : 'danger'"><span class="dot" :class="x.active === 'active' ? 'on' : 'off'" /> {{ x.active }} · {{ x.enabled }}</span></td>
            <td class="actions" v-if="x.exists">
              <button v-if="x.active !== 'active'" class="btn sm icon ghost" :title="t('settings.start')" @click="svc(x.name, 'start')"><Play /></button>
              <button v-else class="btn sm icon ghost" :title="t('settings.stop')" :disabled="x.core" @click="svc(x.name, 'stop')"><Square /></button>
              <button class="btn sm icon ghost" :title="t('settings.restart')" @click="svc(x.name, 'restart')"><RotateCw /></button>
              <button v-if="x.enabled === 'enabled'" class="btn sm" :disabled="x.core" @click="svc(x.name, 'disable')">{{ t('settings.disable') }}</button>
              <button v-else class="btn sm" @click="svc(x.name, 'enable')">{{ t('settings.enable') }}</button>
            </td>
            <td v-else></td>
          </tr>
        </tbody>
      </table>
    </div>
  </template>

  <template v-else-if="s && tab === 'clients'">
    <div class="grid grid-2">
      <div class="card">
        <div class="card-head"><h2><FolderOpen /> {{ t('settings.clientsShareTitle') }}</h2></div>
        <p class="small muted">{{ t('settings.clientsShareHint') }}</p>
        <dl class="kv mt-2">
          <dt><Monitor class="inl" /> Windows</dt><dd><div class="xs muted">{{ t('settings.clientsShareWindows') }}</div><code>{{ ex.win }}</code></dd>
          <dt><Apple class="inl" /> macOS</dt><dd><div class="xs muted">{{ t('settings.clientsShareMac') }}</div><code>{{ ex.smb }}</code></dd>
          <dt><Laptop class="inl" /> Linux</dt><dd><div class="xs muted">{{ t('settings.clientsShareLinux') }}</div><code>{{ ex.smb }}</code><pre class="xs mt-1">{{ ex.cifs }}</pre></dd>
          <dt>NFS</dt><dd><div class="xs muted">{{ t('settings.clientsShareNfs') }}</div><pre class="xs mt-1">{{ ex.nfs }}</pre></dd>
        </dl>
        <p class="small muted mt-2">{{ t('settings.clientsShareNote') }}</p>
      </div>
      <div class="card">
        <div class="card-head"><h2><KeyRound /> {{ t('settings.clientsLoginTitle') }}</h2></div>
        <p class="small muted">{{ t('settings.clientsLoginHint') }}</p>
        <dl class="kv mt-2">
          <dt>{{ t('settings.clientsLdapServer') }}</dt><dd><code>ldaps://{{ host() }}:636</code></dd>
          <dt>{{ t('settings.clientsBaseDn') }}</dt><dd><code>{{ s.ldap.base_dn }}</code></dd>
          <dt>CA</dt><dd><a class="btn sm" :href="api.url('/public/ca.crt')"><Download /> {{ t('settings.caDownload') }}</a></dd>
        </dl>
        <h3 class="mt-3"><Laptop class="inl" /> {{ t('settings.clientsLoginLinux') }}</h3>
        <p class="small muted">{{ t('settings.clientsLoginLinuxHint') }}</p>
        <pre class="xs">sudo bash join-simplenas.sh --sudo</pre>
        <div class="btn-row mt-1"><a class="btn primary" :href="api.url('/clients/join-linux.sh')" download><Download /> {{ t('settings.joinDownload') }}</a></div>
        <h3 class="mt-3"><Apple class="inl" /> {{ t('settings.clientsLoginMac') }}</h3>
        <p class="small" style="white-space: pre-line">{{ t('settings.clientsLoginMacSteps', { host: host(), base: s.ldap.base_dn }) }}</p>
        <h3 class="mt-3"><Monitor class="inl" /> Windows</h3>
        <p class="small muted">{{ t('settings.clientsLoginWindows') }}</p>
      </div>
    </div>
  </template>

  <template v-else-if="s && tab === 'system'">
    <div class="grid grid-2">
      <div class="card">
        <div class="card-head"><h2><Info /> {{ t('settings.about') }}</h2></div>
        <dl class="kv" v-if="info">
          <dt>{{ t('dashboard.hostname') }}</dt><dd>{{ info.hostname }}</dd>
          <dt>{{ t('dashboard.model') }}</dt><dd>{{ info.model }}</dd>
          <dt>{{ t('dashboard.os') }}</dt><dd>{{ info.os }}</dd>
          <dt>{{ t('dashboard.kernel') }}</dt><dd>{{ info.kernel }}</dd>
          <dt>{{ t('common.version') }}</dt><dd>SimpleNAS {{ info.version }}</dd>
        </dl>
      </div>
      <div class="card">
        <div class="card-head"><h2><ShieldCheck /> {{ t('settings.localAdmin') }}</h2></div>
        <p class="small muted">{{ t('settings.localAdminHint') }}</p>
        <ToggleRow v-model="la.enabled" :title="t('settings.localAdminEnabled')" />
        <div class="form-grid mt-1">
          <div class="field"><label>{{ t('settings.localAdminUser') }}</label><input v-model="la.username" type="text" /></div>
          <div class="field"><label>{{ t('settings.localAdminPassword') }}</label><input v-model="la.password" type="password" minlength="8" autocomplete="new-password" /></div>
        </div>
        <div class="btn-row mt-2"><button class="btn primary" :disabled="busy" @click="saveLocalAdmin"><Save /> {{ t('common.save') }}</button></div>
      </div>
      <div class="card">
        <div class="card-head"><h2><Power /> {{ t('settings.power') }}</h2></div>
        <div class="btn-row">
          <button class="btn" @click="power('restart-service')"><RotateCw /> {{ t('settings.restartService') }}</button>
          <button class="btn" @click="power('reboot')"><RotateCw /> {{ t('settings.reboot') }}</button>
          <button class="btn danger" @click="power('shutdown')"><Power /> {{ t('settings.shutdown') }}</button>
        </div>
      </div>
    </div>
  </template>

  <template v-else-if="tab === 'update'">
    <div class="grid grid-2">
      <UpdateCard />
      <div class="card">
        <div class="card-head"><h2><Archive /> {{ t('backups.title') }}</h2><button class="btn sm ghost" @click="loadBackups"><RefreshCw /></button></div>
        <p class="small muted">{{ t('backups.hint') }}</p>
        <div class="flex mt-2">
          <input v-model="backupReason" type="text" class="grow" :placeholder="t('backups.reason')" maxlength="120" @keydown.enter.prevent="createBackup" />
          <button class="btn primary" :disabled="backupBusy" @click="createBackup"><Plus /> {{ t('backups.create') }}</button>
        </div>
        <div v-if="backups.length" class="mt-2">
          <div v-for="b in backups" :key="b.name" class="list-item" style="padding: 0.6rem 0.2rem">
            <Archive width="16" height="16" class="muted" style="flex: none" />
            <div class="grow">
              <div class="mono small truncate" :title="b.path">{{ b.name }}</div>
              <div class="xs muted">{{ fmtDate(b.created, currentLocale()) }} · {{ fmtBytes(b.size) }} · {{ b.version }}<template v-if="b.reason"> · {{ t('backups.reasonLabel') }}: {{ b.reason }}</template><template v-if="b.has_ldap"> · {{ t('backups.withLdap') }}</template></div>
            </div>
            <a class="btn sm icon ghost" :href="api.url('/system/backups/' + encodeURIComponent(b.name))" download :title="t('common.download')"><Download /></a>
            <button class="btn sm icon ghost danger-text" :title="t('common.delete')" @click="deleteBackup(b)"><Trash2 /></button>
          </div>
        </div>
        <div v-else class="empty small">{{ t('backups.none') }}</div>
      </div>
    </div>
  </template>
</template>
