// Pure helpers for manifest-driven forms (plugin settings, share options, job params).
// No Vue imports: everything here is unit-tested with vitest in a plain Node environment.

/** `{de: '…', en: '…'}` as delivered by the API; a plain string is tolerated. */
export type LocalizedText = Record<string, string> | string | null | undefined

export type FieldType = 'string' | 'password' | 'bool' | 'int' | 'select' | 'path' | 'text' | 'share' | 'mount'

export interface FieldOption {
  value: string | number
  label?: LocalizedText
}

export interface FieldSpec {
  key: string
  type: FieldType
  label?: LocalizedText
  help?: LocalizedText
  required?: boolean
  default?: unknown
  secret?: boolean
  options?: FieldOption[]
  min?: number
  max?: number
}

export type Values = Record<string, unknown>

/** Secret values arrive from the backend as this placeholder and must not be sent back unchanged. */
export const SECRET_PLACEHOLDER = '••••••'

/** i18n keys returned by {@link validate}. */
export const MSG = {
  required: 'plugins.validation.required',
  integer: 'plugins.validation.integer',
  min: 'plugins.validation.min',
  max: 'plugins.validation.max',
  option: 'plugins.validation.option',
} as const

export type MessageKey = (typeof MSG)[keyof typeof MSG]

/** Picks the text for `locale`, falling back to English, then to any value, then to `fallback`. */
export function localize(text: LocalizedText, locale: string, fallback = ''): string {
  if (!text) return fallback
  if (typeof text === 'string') return text
  const direct = text[locale]
  if (direct) return direct
  if (text.en) return text.en
  const first = Object.values(text).find((v) => !!v)
  return first || fallback
}

function isTextType(type: FieldType): boolean {
  return type === 'string' || type === 'password' || type === 'path' || type === 'text' || type === 'share' || type === 'mount'
}

function typeDefault(field: FieldSpec): unknown {
  switch (field.type) {
    case 'bool':
      return false
    case 'int':
      return null
    case 'select':
      return ''
    default:
      return ''
  }
}

/** Initial values for a form: the manifest default or a sensible empty value per type. */
export function defaults(fields: FieldSpec[]): Values {
  const out: Values = {}
  for (const f of fields) out[f.key] = f.default !== undefined ? f.default : typeDefault(f)
  return out
}

function coerceBool(v: unknown): boolean {
  if (typeof v === 'boolean') return v
  if (typeof v === 'number') return v !== 0
  if (typeof v === 'string') {
    const s = v.trim().toLowerCase()
    return s === 'true' || s === '1' || s === 'yes' || s === 'on'
  }
  return !!v
}

function coerceInt(v: unknown): unknown {
  if (v === undefined || v === null) return undefined
  if (typeof v === 'number') return v
  if (typeof v === 'string') {
    const s = v.trim()
    if (s === '') return undefined
    if (/^[+-]?\d+$/.test(s)) return Number(s)
    return v // leave the garbage in place so validate() can report it
  }
  if (typeof v === 'boolean') return v ? 1 : 0
  return v
}

function coerceSelect(field: FieldSpec, v: unknown): unknown {
  if (v === undefined || v === null) return undefined
  if (typeof v === 'string' && v === '') return undefined
  const opts = field.options || []
  if (opts.some((o) => o.value === v)) return v
  // "3" for a numeric option 3 (HTML selects always deliver strings).
  const numeric = opts.find((o) => typeof o.value === 'number' && String(o.value) === String(v))
  if (numeric) return numeric.value
  return v
}

/**
 * Converts form values (strings from inputs) into the types the manifest declares.
 * Keys that are not declared in `fields` are kept untouched; empty optional values become `undefined`
 * (and therefore disappear from JSON).
 */
export function coerce(fields: FieldSpec[], values: Values): Values {
  const out: Values = { ...values }
  for (const f of fields) {
    const v = values[f.key]
    switch (f.type) {
      case 'bool':
        out[f.key] = coerceBool(v)
        break
      case 'int':
        out[f.key] = coerceInt(v)
        break
      case 'select':
        out[f.key] = coerceSelect(f, v)
        break
      default:
        if (isTextType(f.type)) {
          if (v === undefined || v === null) out[f.key] = undefined
          else if (typeof v !== 'string') out[f.key] = String(v)
        }
    }
    if (out[f.key] === undefined) delete out[f.key]
  }
  return out
}

function isEmpty(v: unknown): boolean {
  return v === undefined || v === null || (typeof v === 'string' && v.trim() === '')
}

/** Validates (already coerced or raw) values. Returns `{ fieldKey: i18nMessageKey }`, empty when valid. */
export function validate(fields: FieldSpec[], values: Values): Record<string, MessageKey> {
  const errors: Record<string, MessageKey> = {}
  for (const f of fields) {
    const v = values[f.key]
    if (f.type === 'bool') continue
    if (isEmpty(v)) {
      if (f.required) errors[f.key] = MSG.required
      continue
    }
    if (f.type === 'int') {
      const n = typeof v === 'string' ? coerceInt(v) : v
      if (typeof n !== 'number' || !Number.isInteger(n)) {
        errors[f.key] = MSG.integer
        continue
      }
      if (f.min !== undefined && n < f.min) errors[f.key] = MSG.min
      else if (f.max !== undefined && n > f.max) errors[f.key] = MSG.max
      continue
    }
    if (f.type === 'select') {
      const opts = f.options || []
      if (opts.length && !opts.some((o) => o.value === v || String(o.value) === String(v))) errors[f.key] = MSG.option
    }
  }
  return errors
}

/** True when `v` is the masked secret the backend sent (exactly the placeholder or only bullets). */
export function isPlaceholder(v: unknown, placeholder: string = SECRET_PLACEHOLDER): boolean {
  if (typeof v !== 'string' || v === '') return false
  if (v === placeholder) return true
  return /^[•]+$/.test(v)
}

function isSecretField(f: FieldSpec): boolean {
  return !!f.secret || f.type === 'password'
}

/**
 * Removes secret fields whose value is still the placeholder so the backend keeps the stored value.
 * Non-secret fields and unknown keys pass through.
 */
export function stripUnchangedSecrets(fields: FieldSpec[], values: Values, placeholder: string = SECRET_PLACEHOLDER): Values {
  const out: Values = { ...values }
  for (const f of fields) {
    if (isSecretField(f) && isPlaceholder(out[f.key], placeholder)) delete out[f.key]
  }
  return out
}

/** Convenience for saving: coerce, then strip unchanged secrets. */
export function prepareForSave(fields: FieldSpec[], values: Values, placeholder: string = SECRET_PLACEHOLDER): Values {
  return stripUnchangedSecrets(fields, coerce(fields, values), placeholder)
}
