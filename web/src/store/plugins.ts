import { reactive } from 'vue'
import { api, ApiError } from '../api'
import type { FieldSpec, LocalizedText } from '../lib/schemaForm'
import type { PluginState } from '../lib/pluginNav'

export interface PluginHealth {
  status: 'ok' | 'degraded' | 'error' | 'unknown' | string
  message?: string
  details?: Record<string, unknown>
}

export interface PluginJob {
  kind: string
  label?: LocalizedText
  params?: FieldSpec[]
}

export interface Plugin {
  id: string
  name: string
  version: string
  description?: LocalizedText
  homepage?: string
  enabled: boolean
  state: PluginState
  error?: string | null
  health?: PluginHealth | null
  nav?: { label?: LocalizedText; icon?: string | null } | null
  ui?: { mode?: 'none' | 'generic' | 'iframe' | string; entry?: string; users?: boolean } | null
  has_settings?: boolean
  settings?: FieldSpec[]
  share_options?: FieldSpec[]
  jobs?: PluginJob[]
  requirements?: { ok: boolean; problems?: string[] } | null
  update_available?: string | null
  installed_at?: string
}

export interface PluginList {
  plugins: Plugin[]
  protocol: number
  catalog_configured: boolean
}

export const plugins = reactive({
  items: [] as Plugin[],
  protocol: 0,
  catalogConfigured: false,
  loaded: false,
  loading: false,
  /** Last load error (ApiError message); 401/403 are swallowed for non-admins. */
  error: '' as string,
  forbidden: false,

  byId(id: string): Plugin | undefined {
    return this.items.find((p) => p.id === id)
  },
  /** Enabled plugins that declare share options (for the share editor). */
  get withShareOptions(): Plugin[] {
    return this.items.filter((p) => p.enabled && Array.isArray(p.share_options) && p.share_options.length > 0)
  },

  async load(force = false): Promise<void> {
    if (this.loading) return
    if (this.loaded && !force) return
    this.loading = true
    try {
      const r = await api.get<PluginList>('/plugins')
      this.items = Array.isArray(r?.plugins) ? r.plugins : []
      this.protocol = r?.protocol || 0
      this.catalogConfigured = !!r?.catalog_configured
      this.error = ''
      this.forbidden = false
    } catch (e) {
      const err = e as ApiError
      this.forbidden = err?.status === 403 || err?.status === 401
      this.error = this.forbidden ? '' : err?.message || String(e)
      if (!this.forbidden) throw e
    } finally {
      this.loaded = true
      this.loading = false
    }
  },
  async refresh(): Promise<void> {
    return this.load(true)
  },
  /** Replaces one plugin after a lifecycle call returned `{plugin}`. */
  upsert(p: Plugin) {
    const i = this.items.findIndex((x) => x.id === p.id)
    if (i >= 0) this.items.splice(i, 1, p)
    else this.items.push(p)
  },
  remove(id: string) {
    const i = this.items.findIndex((x) => x.id === id)
    if (i >= 0) this.items.splice(i, 1)
  },
  clear() {
    this.items = []
    this.loaded = false
    this.error = ''
    this.forbidden = false
  },
})
