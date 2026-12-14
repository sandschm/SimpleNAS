<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { RouterLink, RouterView, useRoute, useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { auth } from '@/store/auth'
import { ui } from '@/store/ui'
import { plugins } from '@/store/plugins'
import { setLocale, currentLocale } from '@/i18n'
import { api } from '@/api'
import { buildPluginNav, navLabel } from '@/lib/pluginNav'
import { pluginIcon } from '@/lib/pluginIcons'
import {
  LayoutDashboard, FolderOpen, HardDrive, Share2, Users, Container, Settings, LogOut, Sun, Moon, Menu, Server, CircleUserRound, Languages, Puzzle, TriangleAlert, CalendarClock,
} from 'lucide-vue-next'

const { t, locale } = useI18n()
const route = useRoute()
const router = useRouter()
const info = ref<{ hostname: string; version: string; maintenance?: string | null }>({ hostname: '', version: '', maintenance: null })

async function loadPlugins() {
  if (!auth.user) return
  try {
    await plugins.load(true)
  } catch {
    /* the sidebar simply shows no plugin entries */
  }
}
onMounted(async () => {
  try { info.value = await api.get('/public/info') } catch { /* ignore */ }
  loadPlugins()
})
watch(() => auth.user?.username, (u) => { if (u) loadPlugins(); else plugins.clear() })

const nav = computed(() => {
  const base = auth.isAdmin
    ? [
        { to: '/', icon: LayoutDashboard, label: t('nav.dashboard') },
        { to: '/files', icon: FolderOpen, label: t('nav.files') },
        { to: '/storage', icon: HardDrive, label: t('nav.storage') },
        { to: '/shares', icon: Share2, label: t('nav.shares') },
        { to: '/users', icon: Users, label: t('nav.users') },
        { to: '/docker', icon: Container, label: t('nav.docker') },
        { to: '/plugins', icon: Puzzle, label: t('nav.plugins') },
        { to: '/schedules', icon: CalendarClock, label: t('nav.schedules') },
        { to: '/settings', icon: Settings, label: t('nav.settings') },
      ]
    : [
        { to: '/my', icon: Share2, label: t('nav.myShares') },
        { to: '/files', icon: FolderOpen, label: t('nav.files') },
        { to: '/profile', icon: CircleUserRound, label: t('nav.profile') },
      ]
  const extra = buildPluginNav(plugins.items, { admin: auth.isAdmin, locale: locale.value }).map((e) => ({ to: e.to, icon: pluginIcon(e.icon), label: e.label }))
  return [...base, ...extra]
})
const title = computed(() => {
  if (route.name === 'plugin') {
    const p = plugins.byId(String(route.params.id || ''))
    if (p) return p.nav?.label ? navLabel(p, locale.value) : p.name
  }
  return route.meta.title ? t(route.meta.title as string) : 'SimpleNAS'
})
const maintenance = computed(() => auth.isAdmin && info.value.maintenance === 'upgrade_required')
async function logout() {
  await auth.logout()
  router.push({ name: 'login' })
}
function toggleLocale() {
  setLocale(currentLocale() === 'de' ? 'en' : 'de')
}
</script>

<template>
  <div class="shell">
    <div v-if="ui.sidebarOpen" class="backdrop" @click="ui.sidebarOpen = false" />
    <aside class="sidebar" :class="{ open: ui.sidebarOpen }">
      <div class="brand">
        <div class="logo"><Server width="20" height="20" /></div>
        <div>
          <div class="name">SimpleNAS</div>
          <div class="sub">{{ info.hostname || '…' }}</div>
        </div>
      </div>
      <nav class="nav col" style="gap: 0.15rem">
        <RouterLink v-for="n in nav" :key="n.to" :to="n.to" @click="ui.sidebarOpen = false">
          <component :is="n.icon" /> {{ n.label }}
        </RouterLink>
      </nav>
      <div class="spacer" />
      <nav class="nav col" style="gap: 0.15rem">
        <RouterLink v-if="auth.isAdmin" to="/profile" @click="ui.sidebarOpen = false"><CircleUserRound /> {{ auth.user?.display_name || auth.user?.username }}</RouterLink>
        <a href="#" @click.prevent="logout"><LogOut /> {{ t('common.logout') }}</a>
      </nav>
      <div class="foot">SimpleNAS {{ info.version }}</div>
    </aside>
    <div class="main">
      <header class="topbar">
        <button class="btn ghost icon hamburger" @click="ui.sidebarOpen = !ui.sidebarOpen"><Menu /></button>
        <h1>{{ title }}</h1>
        <button class="btn ghost sm" :title="t('common.language')" @click="toggleLocale"><Languages /> {{ currentLocale().toUpperCase() }}</button>
        <button class="btn ghost icon" :title="t('common.theme')" @click="ui.toggleTheme()">
          <Sun v-if="ui.theme === 'dark'" /><Moon v-else />
        </button>
      </header>
      <div v-if="maintenance" class="alert warn" style="margin: 1rem 1.4rem 0; align-items: center">
        <TriangleAlert />
        <span class="grow" style="white-space: pre-line">{{ t('update.maintenance') }}</span>
        <RouterLink class="btn sm" to="/settings?tab=update">{{ t('update.maintenanceLink') }}</RouterLink>
      </div>
      <main class="content">
        <RouterView />
      </main>
    </div>
  </div>
</template>
