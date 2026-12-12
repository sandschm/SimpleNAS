import { reactive, watch } from 'vue'

type Theme = 'light' | 'dark'

const stored = (localStorage.getItem('simplenas.theme') as Theme | null) || null
const prefersDark = window.matchMedia?.('(prefers-color-scheme: dark)').matches

export const ui = reactive({
  theme: (stored || (prefersDark ? 'dark' : 'light')) as Theme,
  sidebarOpen: false,
  toggleTheme() {
    this.theme = this.theme === 'dark' ? 'light' : 'dark'
  },
})

function applyTheme(t: Theme) {
  document.documentElement.dataset.theme = t
  localStorage.setItem('simplenas.theme', t)
}
applyTheme(ui.theme)
watch(() => ui.theme, applyTheme)
