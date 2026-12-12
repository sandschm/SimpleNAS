import { reactive } from 'vue'
import { api } from '../api'

export interface Principal {
  username: string
  display_name: string
  role: 'admin' | 'user'
  groups: string[]
  uid: number
  gid: number
  home?: string
  local: boolean
}

export const auth = reactive({
  user: null as Principal | null,
  csrf: '',
  loaded: false,
  get isAdmin() {
    return this.user?.role === 'admin'
  },
  async load() {
    try {
      const r = await api.get<{ user: Principal; csrf: string }>('/auth/me')
      this.user = r.user
      this.csrf = r.csrf
    } catch {
      this.user = null
      this.csrf = ''
    } finally {
      this.loaded = true
    }
  },
  async login(username: string, password: string) {
    const r = await api.post<{ user: Principal; csrf: string }>('/auth/login', { username, password })
    this.user = r.user
    this.csrf = r.csrf
  },
  async logout() {
    try {
      await api.post('/auth/logout')
    } finally {
      this.user = null
      this.csrf = ''
    }
  },
  clear() {
    this.user = null
    this.csrf = ''
  },
})
