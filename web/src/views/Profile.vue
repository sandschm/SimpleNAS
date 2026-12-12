<script setup lang="ts">
import { reactive } from 'vue'
import { useI18n } from 'vue-i18n'
import { api } from '@/api'
import { toast } from '@/composables/toast'
import { apiErrorText } from '@/i18n'
import { auth } from '@/store/auth'
import { KeyRound, CircleUserRound } from 'lucide-vue-next'

const { t } = useI18n()
const f = reactive({ current: '', a: '', b: '', busy: false })
async function change() {
  if (f.a !== f.b) return toast.error(t('common.passwordMismatch'))
  f.busy = true
  try { await api.post('/auth/password', { current_password: f.current, new_password: f.a }); toast.success(t('profile.changed')); Object.assign(f, { current: '', a: '', b: '' }) } catch (e) { toast.error(apiErrorText(e)) } finally { f.busy = false }
}
</script>

<template>
  <div class="grid grid-2">
    <div class="card">
      <div class="card-head"><h2><CircleUserRound /> {{ auth.user?.display_name || auth.user?.username }}</h2><span class="badge" :class="auth.isAdmin ? 'accent' : ''">{{ auth.user?.role }}</span></div>
      <dl class="kv">
        <dt>{{ t('users.username') }}</dt><dd>{{ auth.user?.username }}</dd>
        <dt v-if="auth.user?.home">{{ t('users.home') }}</dt><dd v-if="auth.user?.home" class="mono">{{ auth.user?.home }}</dd>
        <dt>{{ t('profile.memberOf') }}</dt><dd><div class="chip-list"><span v-for="g in auth.user?.groups" :key="g" class="badge">{{ g }}</span><span v-if="!auth.user?.groups?.length" class="muted">–</span></div></dd>
      </dl>
    </div>
    <div class="card">
      <div class="card-head"><h2><KeyRound /> {{ t('profile.changePassword') }}</h2></div>
      <p v-if="auth.user?.local" class="small muted">{{ t('profile.localAdminHint') }}</p>
      <form v-else class="col gap-2" @submit.prevent="change">
        <div class="field"><label>{{ t('profile.current') }}</label><input v-model="f.current" type="password" required autocomplete="current-password" /></div>
        <div class="field"><label>{{ t('common.newPassword') }}</label><input v-model="f.a" type="password" required minlength="8" autocomplete="new-password" /></div>
        <div class="field"><label>{{ t('common.repeatPassword') }}</label><input v-model="f.b" type="password" required autocomplete="new-password" /></div>
        <div><button class="btn primary" type="submit" :disabled="f.busy">{{ t('common.save') }}</button></div>
      </form>
    </div>
  </div>
</template>
