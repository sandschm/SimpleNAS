<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { api } from '@/api'
import { toast } from '@/composables/toast'
import { apiErrorText } from '@/i18n'
import { copyText } from '@/utils'
import { auth } from '@/store/auth'
import { Share2, Copy, House, Lock, PenLine } from 'lucide-vue-next'

const { t } = useI18n()
const shares = ref<any[]>([])
const host = ref('')
onMounted(async () => {
  try { shares.value = await api.get('/me/shares'); host.value = (await api.get('/public/info')).hostname } catch (e) { toast.error(apiErrorText(e)) }
})
async function copy(s: string) { await copyText(s); toast.info(t('common.copied')) }
</script>

<template>
  <p class="muted">{{ t('my.intro') }}</p>
  <div class="grid grid-2">
    <div v-if="auth.user?.home" class="card">
      <div class="card-head"><h2><House /> {{ t('my.home') }}</h2><span class="badge success"><PenLine /> {{ t('common.readWrite') }}</span></div>
      <p class="small muted">{{ t('my.homeHint') }}</p>
      <div class="flex small"><code class="grow">\\{{ host }}.local\{{ auth.user?.username }}</code><button class="btn sm icon ghost" @click="copy(`\\\\${host}.local\\${auth.user?.username}`)"><Copy /></button></div>
      <div class="flex small"><code class="grow">smb://{{ host }}.local/{{ auth.user?.username }}</code><button class="btn sm icon ghost" @click="copy(`smb://${host}.local/${auth.user?.username}`)"><Copy /></button></div>
    </div>
    <div v-for="sh in shares" :key="sh.id" class="card">
      <div class="card-head"><h2><Share2 /> {{ sh.name }}</h2><span class="badge" :class="sh.write ? 'success' : ''"><PenLine v-if="sh.write" /><Lock v-else /> {{ sh.write ? t('common.readWrite') : t('common.readOnly') }}</span></div>
      <p v-if="sh.comment" class="small muted">{{ sh.comment }}</p>
      <div class="flex small"><code class="grow">{{ sh.connect.unc_path }}</code><button class="btn sm icon ghost" @click="copy(sh.connect.unc_path)"><Copy /></button></div>
      <div class="flex small"><code class="grow">{{ sh.connect.smb_url }}</code><button class="btn sm icon ghost" @click="copy(sh.connect.smb_url)"><Copy /></button></div>
      <div v-if="sh.connect.nfs_path" class="flex small"><code class="grow">{{ sh.connect.nfs_path }}</code><button class="btn sm icon ghost" @click="copy(sh.connect.nfs_path)"><Copy /></button></div>
    </div>
    <div v-if="!shares.length && !auth.user?.home" class="card empty" style="grid-column: 1 / -1"><Share2 /><div>{{ t('my.none') }}</div></div>
  </div>
</template>
