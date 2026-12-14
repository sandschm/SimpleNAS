import { describe, expect, it } from 'vitest'
import { buildPluginNav, NAV_STATES, navLabel, showsInNav, type NavPluginLike } from './pluginNav'

const base = (extra: Partial<NavPluginLike> = {}): NavPluginLike => ({
  id: 'clamav', name: 'ClamAV', enabled: true, state: 'running',
  nav: { label: { de: 'Virenscanner', en: 'Antivirus' }, icon: 'shield' }, ui: { mode: 'generic', users: false }, ...extra,
})
const admin = { admin: true, locale: 'de' }
const user = { admin: false, locale: 'de' }

describe('showsInNav', () => {
  it.each(['installed', 'starting', 'running', 'stopped', 'restarting', 'error', 'incompatible'].map((s) => [s, NAV_STATES.includes(s)]))(
    'state %s → %j (admin)', (state, expected) => expect(showsInNav(base({ state }), admin)).toBe(expected),
  )
  it('hides disabled plugins even when running', () => {
    expect(showsInNav(base({ enabled: false }), admin)).toBe(false)
  })
  it('hides plugins without nav', () => {
    expect(showsInNav(base({ nav: null }), admin)).toBe(false)
    expect(showsInNav(base({ nav: undefined }), admin)).toBe(false)
  })
  it('shows plugins to users only with ui.users', () => {
    expect(showsInNav(base(), user)).toBe(false)
    expect(showsInNav(base({ ui: { mode: 'iframe', users: true } }), user)).toBe(true)
    expect(showsInNav(base({ ui: null }), user)).toBe(false)
    expect(showsInNav(base({ ui: { mode: 'iframe', users: true }, state: 'stopped' }), user)).toBe(false)
  })
})

describe('navLabel', () => {
  it.each([
    ['locale match', base(), 'de', 'Virenscanner'],
    ['english', base(), 'en', 'Antivirus'],
    ['english fallback', base({ nav: { label: { en: 'Antivirus' } } }), 'de', 'Antivirus'],
    ['any language fallback', base({ nav: { label: { fr: 'Antivirus FR' } } }), 'de', 'Antivirus FR'],
    ['plain string label', base({ nav: { label: 'Plain' as any } }), 'de', 'Plain'],
    ['no label → name', base({ nav: { icon: 'shield' } }), 'de', 'ClamAV'],
    ['no label, no name → id', base({ name: undefined, nav: {} }), 'de', 'clamav'],
    ['empty object label → name', base({ nav: { label: {} } }), 'en', 'ClamAV'],
  ])('%s', (_n, p, locale, expected) => expect(navLabel(p, locale)).toBe(expected))
})

describe('buildPluginNav', () => {
  const list: NavPluginLike[] = [
    base(),
    base({ id: 'rclone', name: 'Cloud Sync', state: 'starting', nav: { label: { de: 'Cloud', en: 'Cloud' }, icon: 'cloud-upload' }, ui: { mode: 'iframe', users: true } }),
    base({ id: 'off', enabled: false }),
    base({ id: 'crashed', state: 'error' }),
    base({ id: 'silent', nav: null }),
    base({ id: 'odd icon', nav: { label: { en: 'Odd' }, icon: 'rocket' }, state: 'restarting' }),
  ]
  it('builds entries for admins in list order', () => {
    expect(buildPluginNav(list, admin)).toEqual([
      { id: 'clamav', to: '/plugins/clamav', icon: 'shield', label: 'Virenscanner' },
      { id: 'rclone', to: '/plugins/rclone', icon: 'cloud-upload', label: 'Cloud' },
      { id: 'odd icon', to: '/plugins/odd%20icon', icon: 'puzzle', label: 'Odd' },
    ])
  })
  it('restricts users to ui.users plugins', () => {
    expect(buildPluginNav(list, user).map((e) => e.id)).toEqual(['rclone'])
  })
  it('uses the requested locale', () => {
    expect(buildPluginNav(list, { admin: true, locale: 'en' })[0]!.label).toBe('Antivirus')
  })
  it('returns an empty list for no plugins', () => {
    expect(buildPluginNav([], admin)).toEqual([])
  })
})
