import { describe, expect, it } from 'vitest'
import {
  coerce, defaults, isPlaceholder, localize, MSG, prepareForSave, SECRET_PLACEHOLDER, stripUnchangedSecrets, validate, type FieldSpec,
} from './schemaForm'

const fields: FieldSpec[] = [
  { key: 'dir', type: 'path', label: { de: 'Quarantäne', en: 'Quarantine' }, required: true, default: '/srv/q' },
  { key: 'token', type: 'password', label: { de: 'Token', en: 'Token' }, secret: true },
  { key: 'pw2', type: 'password', label: { en: 'Password without secret flag' } },
  { key: 'on', type: 'bool', label: { de: 'An', en: 'On' }, default: true },
  { key: 'count', type: 'int', label: { de: 'Anzahl', en: 'Count' }, min: 1, max: 10 },
  { key: 'mode', type: 'select', label: { de: 'Modus', en: 'Mode' }, options: [{ value: 'a' }, { value: 'b' }, { value: 3 }] },
  { key: 'notes', type: 'text', label: { de: 'Notizen', en: 'Notes' } },
  { key: 'share', type: 'share', label: { de: 'Freigabe', en: 'Share' }, required: true },
  { key: 'mnt', type: 'mount', label: { de: 'Laufwerk', en: 'Mount' } },
]
const byKey = (k: string) => fields.find((f) => f.key === k)!

describe('localize', () => {
  it.each([
    [{ de: 'Hallo', en: 'Hello' }, 'de', 'Hallo'],
    [{ de: 'Hallo', en: 'Hello' }, 'en', 'Hello'],
    [{ en: 'Hello' }, 'de', 'Hello'],
    [{ fr: 'Salut' }, 'de', 'Salut'],
    ['plain', 'de', 'plain'],
    [undefined, 'de', ''],
    [null, 'en', ''],
    [{}, 'en', ''],
  ])('%j in %s → %s', (text, locale, expected) => {
    expect(localize(text as any, locale)).toBe(expected)
  })
  it('uses the fallback when nothing matches', () => {
    expect(localize(undefined, 'de', 'x')).toBe('x')
    expect(localize({ de: '' }, 'de', 'x')).toBe('x')
  })
})

describe('defaults', () => {
  it('uses the manifest default or a per-type empty value', () => {
    expect(defaults(fields)).toEqual({ dir: '/srv/q', token: '', pw2: '', on: true, count: null, mode: '', notes: '', share: '', mnt: '' })
  })
  it('keeps falsy explicit defaults', () => {
    expect(defaults([{ key: 'b', type: 'bool', default: false }, { key: 'n', type: 'int', default: 0 }, { key: 's', type: 'string', default: '' }]))
      .toEqual({ b: false, n: 0, s: '' })
  })
  it('returns an empty object for no fields', () => {
    expect(defaults([])).toEqual({})
  })
})

describe('coerce', () => {
  it.each([
    ['true', true], ['TRUE', true], ['1', true], ['yes', true], ['on', true],
    ['false', false], ['0', false], ['', false], ['no', false], ['off', false],
    [true, true], [false, false], [1, true], [0, false], [null, false], [undefined, false],
  ])('bool %j → %j', (input, expected) => {
    expect(coerce([byKey('on')], { on: input }).on).toBe(expected)
  })

  it.each([
    ['5', 5], ['  7 ', 7], ['-3', -3], ['+4', 4], [12, 12], [true, 1], [false, 0],
  ])('int %j → %j', (input, expected) => {
    expect(coerce([byKey('count')], { count: input }).count).toBe(expected)
  })
  it('drops empty ints and keeps junk for validation', () => {
    expect(coerce([byKey('count')], { count: '' })).toEqual({})
    expect(coerce([byKey('count')], { count: null })).toEqual({})
    expect(coerce([byKey('count')], { count: 'abc' })).toEqual({ count: 'abc' })
    expect(coerce([byKey('count')], { count: '1.5' })).toEqual({ count: '1.5' })
  })

  it('maps select values back to numeric options and drops empty selections', () => {
    expect(coerce([byKey('mode')], { mode: '3' }).mode).toBe(3)
    expect(coerce([byKey('mode')], { mode: 'a' }).mode).toBe('a')
    expect(coerce([byKey('mode')], { mode: 'zzz' }).mode).toBe('zzz')
    expect(coerce([byKey('mode')], { mode: '' })).toEqual({})
  })

  it('stringifies text-like values and drops null/undefined', () => {
    expect(coerce([byKey('notes')], { notes: 42 }).notes).toBe('42')
    expect(coerce([byKey('dir')], { dir: '/x' }).dir).toBe('/x')
    expect(coerce([byKey('dir')], { dir: null })).toEqual({})
    expect(coerce([byKey('share'), byKey('mnt')], { share: 'a1', mnt: undefined })).toEqual({ share: 'a1' })
  })

  it('keeps unknown keys untouched', () => {
    expect(coerce(fields, { extra: 'keep', on: 'true' })).toMatchObject({ extra: 'keep', on: true })
  })
})

describe('validate', () => {
  it('passes a complete valid set', () => {
    expect(validate(fields, { dir: '/srv/q', on: false, count: 5, mode: 'a', share: 'a1' })).toEqual({})
  })
  it.each([
    ['required path missing', { share: 'a1' }, { dir: MSG.required }],
    ['required path blank', { dir: '   ', share: 'a1' }, { dir: MSG.required }],
    ['required share missing', { dir: '/x' }, { share: MSG.required }],
    ['int not integer (string)', { dir: '/x', share: 's', count: 'abc' }, { count: MSG.integer }],
    ['int not integer (float)', { dir: '/x', share: 's', count: 1.5 }, { count: MSG.integer }],
    ['int below min', { dir: '/x', share: 's', count: 0 }, { count: MSG.min }],
    ['int above max', { dir: '/x', share: 's', count: 11 }, { count: MSG.max }],
    ['int from string within range', { dir: '/x', share: 's', count: '10' }, {}],
    ['select invalid option', { dir: '/x', share: 's', mode: 'nope' }, { mode: MSG.option }],
    ['select numeric option as string', { dir: '/x', share: 's', mode: '3' }, {}],
    ['select empty optional', { dir: '/x', share: 's', mode: '' }, {}],
    ['bool never required', { dir: '/x', share: 's', on: undefined }, {}],
    ['secret placeholder counts as filled', { dir: '/x', share: 's', token: SECRET_PLACEHOLDER }, {}],
  ])('%s', (_name, values, expected) => {
    expect(validate(fields, values as any)).toEqual(expected)
  })
  it('requires a bool-less required int', () => {
    expect(validate([{ key: 'n', type: 'int', required: true }], {})).toEqual({ n: MSG.required })
    expect(validate([{ key: 'n', type: 'int', required: true }], { n: 0 })).toEqual({})
  })
  it('ignores options when a select declares none', () => {
    expect(validate([{ key: 's', type: 'select' }], { s: 'anything' })).toEqual({})
  })
})

describe('isPlaceholder', () => {
  it.each([
    [SECRET_PLACEHOLDER, true], ['••••', true], ['•', true], ['', false], ['secret', false], ['••x', false], [null, false], [undefined, false], [5, false],
  ])('%j → %j', (v, expected) => {
    expect(isPlaceholder(v)).toBe(expected)
  })
  it('honours a custom placeholder', () => {
    expect(isPlaceholder('***', '***')).toBe(true)
    expect(isPlaceholder('***')).toBe(false)
  })
})

describe('stripUnchangedSecrets', () => {
  it('drops secret and password fields that still hold the placeholder', () => {
    const v = { dir: '/x', token: SECRET_PLACEHOLDER, pw2: SECRET_PLACEHOLDER, notes: SECRET_PLACEHOLDER }
    expect(stripUnchangedSecrets(fields, v)).toEqual({ dir: '/x', notes: SECRET_PLACEHOLDER })
  })
  it('keeps changed secrets and empty strings', () => {
    expect(stripUnchangedSecrets(fields, { token: 'new', pw2: '' })).toEqual({ token: 'new', pw2: '' })
  })
  it('does not mutate the input', () => {
    const v = { token: SECRET_PLACEHOLDER }
    stripUnchangedSecrets(fields, v)
    expect(v).toEqual({ token: SECRET_PLACEHOLDER })
  })
  it('prepareForSave coerces and strips in one go', () => {
    expect(prepareForSave(fields, { dir: '/x', on: 'true', count: '3', token: SECRET_PLACEHOLDER, share: 'a1', mode: '' }))
      .toEqual({ dir: '/x', on: true, count: 3, share: 'a1' })
  })
})
