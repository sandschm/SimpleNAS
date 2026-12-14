// Builds sidebar entries from the plugin list. Pure: no Vue, no i18n.
import type { LocalizedText } from './schemaForm'
import { localize } from './schemaForm'
import { iconName } from './pluginIcons'

export type PluginState = 'installed' | 'starting' | 'running' | 'stopped' | 'restarting' | 'error' | 'incompatible'

export interface NavPluginLike {
  id: string
  name?: string
  enabled: boolean
  state: PluginState | string
  nav?: { label?: LocalizedText; icon?: string | null } | null
  ui?: { mode?: string; entry?: string; users?: boolean } | null
}

export interface PluginNavEntry {
  id: string
  to: string
  /** Whitelisted icon name; resolve with `pluginIcon()` in the component. */
  icon: string
  label: string
}

/** States in which a plugin's page is reachable (the process is up or about to be). */
export const NAV_STATES: readonly string[] = ['running', 'starting', 'restarting']

export interface NavOptions {
  admin: boolean
  locale: string
}

/** Whether a plugin should appear in the sidebar for this viewer. */
export function showsInNav(p: NavPluginLike, opts: NavOptions): boolean {
  if (!p.enabled || !p.nav) return false
  if (!NAV_STATES.includes(p.state)) return false
  if (!opts.admin && !p.ui?.users) return false
  return true
}

/** Label for a plugin entry: `nav.label[locale]`, then English, then any language, then the plugin name or id. */
export function navLabel(p: NavPluginLike, locale: string): string {
  return localize(p.nav?.label, locale, p.name || p.id)
}

export function buildPluginNav(plugins: NavPluginLike[], opts: NavOptions): PluginNavEntry[] {
  return plugins
    .filter((p) => showsInNav(p, opts))
    .map((p) => ({ id: p.id, to: `/plugins/${encodeURIComponent(p.id)}`, icon: iconName(p.nav?.icon), label: navLabel(p, opts.locale) }))
}
