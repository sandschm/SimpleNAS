import { createI18n } from 'vue-i18n'
import de from './de'
import en from './en'

export type Locale = 'de' | 'en'

function detect(): Locale {
  const stored = localStorage.getItem('simplenas.locale')
  if (stored === 'de' || stored === 'en') return stored
  return navigator.language?.toLowerCase().startsWith('de') ? 'de' : 'en'
}

export const i18n = createI18n({
  legacy: false,
  locale: detect(),
  fallbackLocale: 'en',
  messages: { de, en },
  missingWarn: false,
  fallbackWarn: false,
})

export function setLocale(l: Locale) {
  i18n.global.locale.value = l
  localStorage.setItem('simplenas.locale', l)
  document.documentElement.lang = l
}

export function currentLocale(): Locale {
  return i18n.global.locale.value as Locale
}

/** Translates an API error into a user-facing message. */
export function apiErrorText(e: any): string {
  const t = i18n.global.t
  const code = e?.code as string | undefined
  if (code && code !== 'internal' && code !== 'command_failed' && code !== 'bad_request') {
    const key = `errors.${code}`
    const translated = t(key)
    if (translated !== key) {
      const detail = e?.message && !/^(not found|already exists)$/i.test(e.message) ? e.message : ''
      return detail && detail !== translated ? `${translated}: ${detail}` : translated
    }
  }
  return e?.message || t('errors.generic')
}
