import { createRouter, createWebHistory } from 'vue-router'
import { auth } from './store/auth'
import { plugins } from './store/plugins'

export const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: '/login', name: 'login', component: () => import('./views/Login.vue'), meta: { public: true } },
    {
      path: '/',
      component: () => import('./components/AppShell.vue'),
      children: [
        { path: '', name: 'dashboard', component: () => import('./views/Dashboard.vue'), meta: { admin: true, title: 'nav.dashboard' } },
        { path: 'files', name: 'files', component: () => import('./views/Files.vue'), meta: { title: 'nav.files' } },
        { path: 'storage', name: 'storage', component: () => import('./views/Storage.vue'), meta: { admin: true, title: 'nav.storage' } },
        { path: 'shares', name: 'shares', component: () => import('./views/Shares.vue'), meta: { admin: true, title: 'nav.shares' } },
        { path: 'users', name: 'users', component: () => import('./views/Users.vue'), meta: { admin: true, title: 'nav.users' } },
        { path: 'docker', name: 'docker', component: () => import('./views/Docker.vue'), meta: { admin: true, title: 'nav.docker' } },
        { path: 'plugins', name: 'plugins', component: () => import('./views/Plugins.vue'), meta: { admin: true, title: 'nav.plugins' } },
        { path: 'schedules', name: 'schedules', component: () => import('./views/Schedules.vue'), meta: { admin: true, title: 'nav.schedules' } },
        {
          path: 'plugins/:id',
          name: 'plugin',
          component: () => import('./views/PluginView.vue'),
          meta: { title: 'nav.plugins' },
          // Admins may open any plugin page; users only those whose manifest sets ui.users.
          beforeEnter: async (to) => {
            if (auth.isAdmin) return true
            try {
              await plugins.load()
            } catch {
              /* forbidden or unavailable: fall through to the check below */
            }
            const p = plugins.byId(String(to.params.id))
            return p?.ui?.users ? true : '/my'
          },
        },
        { path: 'settings', name: 'settings', component: () => import('./views/Settings.vue'), meta: { admin: true, title: 'nav.settings' } },
        { path: 'my', name: 'my', component: () => import('./views/MyShares.vue'), meta: { title: 'nav.myShares' } },
        { path: 'profile', name: 'profile', component: () => import('./views/Profile.vue'), meta: { title: 'nav.profile' } },
      ],
    },
    { path: '/:pathMatch(.*)*', redirect: '/' },
  ],
})

router.beforeEach(async (to) => {
  if (!auth.loaded) await auth.load()
  if (to.meta.public) {
    if (auth.user) return auth.isAdmin ? '/' : '/my'
    return true
  }
  if (!auth.user) return { name: 'login', query: to.fullPath !== '/' ? { next: to.fullPath } : {} }
  if (to.meta.admin && !auth.isAdmin) return '/my'
  return true
})
