<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute } from 'vue-router'
import { api } from '@/api'
import { toast } from '@/composables/toast'
import { confirmDialog } from '@/composables/confirm'
import { apiErrorText } from '@/i18n'
import { fmtBytes, pct, copyText } from '@/utils'
import ShareEditor from '@/components/ShareEditor.vue'
import { Plus, Pencil, Trash2, Share2, Copy, RefreshCw, Clock, Recycle, UserX, Globe, TriangleAlert, Users, User } from 'lucide-vue-next'

const { t } = useI18n()
const route = useRoute()
const shares = ref<any[]>([])
const editor = ref<{ open: boolean; share: any }>({ open: false, share: null })
const host = ref('')

async function load() {
  try {
    shares.value = await api.get('/shares')
  } catch (e) {
    toast.error(apiErrorText(e))
  }
}
onMounted(async () => {
  await load()
  try { host.value = (await api.get('/public/info')).hostname } catch { /* ignore */ }
  if (route.query.new) editor.value = { open: true, share: null }
})
async function remove(sh: any) {
  const r = await confirmDialog({ title: t('common.delete'), message: t('shares.deleteConfirm', { name: sh.name }), danger: true, confirmText: t('common.delete') })
  if (!r.ok) return
  try {
    await api.del(`/shares/${sh.id}`)
    toast.success(t('shares.deleted'))
    await load()
  } catch (e) {
    toast.error(apiErrorText(e))
  }
}
async function reapply() {
  try {
    await api.post('/shares/apply')
    toast.success(t('shares.applied'))
  } catch (e) {
    toast.error(apiErrorText(e))
  }
}
async function copy(s: string) {
  await copyText(s)
  toast.info(t('common.copied'))
}
</script>

<template>
  <div class="flex between flex-wrap">
    <div class="muted small">{{ t('shares.count', { n: shares.length }) }} · {{ t('shares.homes', { host: host + '.local' }) }}</div>
    <div class="flex">
      <button class="btn" @click="reapply"><RefreshCw /> {{ t('shares.reapply') }}</button>
      <button class="btn primary" @click="editor = { open: true, share: null }"><Plus /> {{ t('shares.newShare') }}</button>
    </div>
  </div>
  <div class="grid grid-2">
    <div v-for="sh in shares" :key="sh.id" class="card">
      <div class="card-head">
        <h2><Share2 /> {{ sh.name }} <span v-if="!sh.enabled" class="badge">{{ t('common.disabled') }}</span></h2>
        <div class="flex">
          <button class="btn sm icon ghost" @click="editor = { open: true, share: sh }"><Pencil /></button>
          <button class="btn sm icon ghost danger-text" @click="remove(sh)"><Trash2 /></button>
        </div>
      </div>
      <div class="mono small truncate">{{ sh.path }}</div>
      <div v-if="sh.comment" class="small muted">{{ sh.comment }}</div>
      <div v-if="!sh.exists" class="alert warn small mt-1"><TriangleAlert /> {{ t('shares.missingDir') }}</div>
      <div class="chip-list mt-1">
        <span v-if="sh.smb" class="badge accent">SMB</span>
        <span v-if="sh.nfs" class="badge accent">NFS</span>
        <span v-if="sh.time_machine" class="badge"><Clock /> Time Machine</span>
        <span v-if="sh.recycle_bin" class="badge"><Recycle /> {{ t('shares.recycle') }}</span>
        <span v-if="sh.guest_ok" class="badge warn"><UserX /> {{ t('shares.guest') }} ({{ sh.guest_access }})</span>
        <span v-if="sh.fstype" class="badge" :class="sh.posix_acl ? '' : 'warn'">{{ sh.fstype }}{{ sh.posix_acl ? '' : ' · ' + t('shares.noAclShort') }}</span>
      </div>
      <div class="chip-list mt-1">
        <span v-for="a in sh.acl" :key="a.subject" class="badge" :class="a.access === 'rw' ? 'success' : ''">
          <Users v-if="a.subject.startsWith('group:')" /><User v-else /> {{ a.subject.split(':')[1] }} · {{ a.access }}
        </span>
      </div>
      <div v-if="sh.total" class="mt-2">
        <div class="bar" :class="{ warn: pct(sh.used, sh.total) > 80, danger: pct(sh.used, sh.total) > 92 }"><span :style="{ width: pct(sh.used, sh.total) + '%' }" /></div>
        <div class="xs muted mt-1">{{ fmtBytes(sh.used) }} / {{ fmtBytes(sh.total) }}</div>
      </div>
      <div class="mt-2 small">
        <div class="flex"><Globe width="14" height="14" class="muted" /><code class="grow truncate">{{ sh.connect.unc_path }}</code><button class="btn sm icon ghost" @click="copy(sh.connect.unc_path)"><Copy /></button></div>
        <div class="flex"><Globe width="14" height="14" class="muted" /><code class="grow truncate">{{ sh.connect.smb_url }}</code><button class="btn sm icon ghost" @click="copy(sh.connect.smb_url)"><Copy /></button></div>
        <div v-if="sh.connect.nfs_path" class="flex"><Globe width="14" height="14" class="muted" /><code class="grow truncate">{{ sh.connect.nfs_path }}</code><button class="btn sm icon ghost" @click="copy(sh.connect.nfs_path)"><Copy /></button></div>
      </div>
    </div>
    <div v-if="!shares.length" class="card empty" style="grid-column: 1 / -1"><Share2 /><div>{{ t('common.noData') }}</div></div>
  </div>
  <ShareEditor v-if="editor.open" :share="editor.share" @close="editor.open = false" @saved="editor.open = false; load()" />
</template>
