<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { auth } from '@/store/auth'
import { api, ApiError } from '@/api'
import { Server, LogIn, Languages, Sun, Moon } from 'lucide-vue-next'
import { setLocale, currentLocale } from '@/i18n'
import { ui } from '@/store/ui'

const { t } = useI18n()
const router = useRouter()
const route = useRoute()
const username = ref('')
const password = ref('')
const error = ref('')
const busy = ref(false)
const host = ref('')
onMounted(async () => {
  try { host.value = (await api.get('/public/info')).hostname } catch { /* ignore */ }
})

async function submit() {
  error.value = ''
  busy.value = true
  try {
    await auth.login(username.value.trim(), password.value)
    const next = (route.query.next as string) || (auth.isAdmin ? '/' : '/my')
    router.push(next)
  } catch (e) {
    if (e instanceof ApiError) {
      error.value = e.code === 'too_many_attempts' ? t('login.tooMany') : e.code === 'disabled' ? t('login.disabled') : t('login.failed')
    } else error.value = t('login.failed')
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div class="login-wrap">
    <div class="card login-card">
      <div class="brand">
        <div class="logo"><Server width="20" height="20" /></div>
        <div><div class="name">SimpleNAS</div><div class="sub">{{ host }}</div></div>
      </div>
      <h2 class="center">{{ t('login.title') }}</h2>
      <p class="center muted small">{{ t('login.subtitle') }}</p>
      <form class="col mt-2" style="gap: 0.9rem" @submit.prevent="submit">
        <div class="field">
          <label>{{ t('login.username') }}</label>
          <input v-model="username" type="text" autocomplete="username" autofocus required />
        </div>
        <div class="field">
          <label>{{ t('login.password') }}</label>
          <input v-model="password" type="password" autocomplete="current-password" required />
        </div>
        <div v-if="error" class="alert danger">{{ error }}</div>
        <button class="btn primary" type="submit" :disabled="busy"><LogIn /> {{ t('login.submit') }}</button>
      </form>
      <div class="flex between mt-2">
        <button class="btn ghost sm" @click="setLocale(currentLocale() === 'de' ? 'en' : 'de')"><Languages /> {{ currentLocale().toUpperCase() }}</button>
        <button class="btn ghost icon sm" @click="ui.toggleTheme()"><Sun v-if="ui.theme === 'dark'" /><Moon v-else /></button>
      </div>
    </div>
  </div>
</template>
