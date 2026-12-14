import { describe, expect, it } from 'vitest'
import {
  COMPOSE_UPDATE_KIND, CRON_PRESETS, composeScheduleFor, composeScheduleSpec, cronForPreset, cronLooksValid, groupSchedules, kindOf,
  normalizeCron, presetFor, runDuration, runState, toSpec, type JobKind, type Schedule,
} from './schedules'

const schedule = (extra: Partial<Schedule> = {}): Schedule => ({
  id: 'abc', name: 'Test', kind: 'core.backup', params: {}, cron: '0 4 * * *', enabled: true, timeout_minutes: 120,
  created: '2026-12-14T00:00:00Z', updated: '2026-12-14T00:00:00Z', last_run: null, next_run: null, orphaned: false, running: false, ...extra,
})
const kinds: JobKind[] = [
  { kind: 'core.backup', source: 'core' },
  { kind: COMPOSE_UPDATE_KIND, source: 'core' },
  { kind: 'plugin.clamav.scan', source: 'plugin:clamav' },
  { kind: 'plugin.rclone.sync', source: 'plugin:rclone' },
]

describe('cron presets', () => {
  it.each(CRON_PRESETS.map((p) => [p.cron, p.id]))('%s is preset %s', (cron, id) => {
    expect(presetFor(cron)).toBe(id)
    expect(cronForPreset(id)).toBe(cron)
  })
  it('tolerates extra whitespace and the @descriptors', () => {
    expect(presetFor('  0   4 * * *')).toBe('daily')
    expect(presetFor('@weekly')).toBe('weekly')
    expect(presetFor('@monthly')).toBe('monthly')
  })
  it.each([['*/15 * * * *'], ['0 5 * * *'], ['@hourly'], ['']])('%j is custom', (cron) => {
    expect(presetFor(cron)).toBe('custom')
  })
  it('custom keeps the current expression and falls back to the default', () => {
    expect(cronForPreset('custom', '30 2 * * 1')).toBe('30 2 * * 1')
    expect(cronForPreset('custom', '   ')).toBe('0 4 * * *')
  })
  it('normalizes whitespace', () => {
    expect(normalizeCron(' 0  4 *\t* * ')).toBe('0 4 * * *')
  })
})

describe('cronLooksValid', () => {
  it.each([['0 4 * * *'], ['*/5 * * * *'], ['0 0 1,15 * MON-FRI'], ['@daily'], ['@yearly']])('%s looks valid', (c) => {
    expect(cronLooksValid(c)).toBe(true)
  })
  it.each([[''], ['0 4 * *'], ['0 4 * * * *'], ['@every 5m'], ['@reboot'], ['0 4 * * $']])('%j looks invalid', (c) => {
    expect(cronLooksValid(c)).toBe(false)
  })
})

describe('toSpec', () => {
  it('keeps only the editable fields', () => {
    const spec = toSpec(schedule({ params: { keep: 5 }, enabled: false, timeout_minutes: 30 }))
    expect(spec).toEqual({ name: 'Test', kind: 'core.backup', cron: '0 4 * * *', enabled: false, timeout_minutes: 30, params: { keep: 5 } })
    expect(Object.keys(spec)).not.toContain('id')
  })
  it('omits empty params', () => {
    expect(toSpec(schedule({ params: {} }))).not.toHaveProperty('params')
    expect(toSpec(schedule({ params: null }))).not.toHaveProperty('params')
  })
})

describe('compose schedules', () => {
  const list = [
    schedule({ id: '1', kind: COMPOSE_UPDATE_KIND, params: { project: 'media', prune: true } }),
    schedule({ id: '2', kind: COMPOSE_UPDATE_KIND, params: { project: 'web' } }),
    schedule({ id: '3', kind: 'core.backup', params: { project: 'media' } }),
  ]
  it('finds the schedule of a project by kind and param', () => {
    expect(composeScheduleFor(list, 'media')?.id).toBe('1')
    expect(composeScheduleFor(list, 'web')?.id).toBe('2')
    expect(composeScheduleFor(list, 'other')).toBeUndefined()
  })
  it('builds a spec with a default name and normalized cron', () => {
    expect(composeScheduleSpec('media', ' 0 4  * * * ', { prune: true })).toEqual({
      name: 'Compose: media', kind: COMPOSE_UPDATE_KIND, params: { project: 'media', prune: true }, cron: '0 4 * * *', enabled: true,
    })
    expect(composeScheduleSpec('media', '@weekly', { enabled: false, name: 'Mine' })).toMatchObject({ name: 'Mine', enabled: false, params: { project: 'media', prune: false } })
  })
})

describe('groupSchedules', () => {
  it('orders core, plugins alphabetically, orphaned last and sorts by name within a group', () => {
    const groups = groupSchedules([
      schedule({ id: 'r', kind: 'plugin.rclone.sync', name: 'Sync' }),
      schedule({ id: 'b2', kind: 'core.backup', name: 'Zweite Sicherung' }),
      schedule({ id: 'o', kind: 'plugin.gone.job', name: 'Lost', orphaned: true }),
      schedule({ id: 'c', kind: 'plugin.clamav.scan', name: 'Scan' }),
      schedule({ id: 'b1', kind: 'core.backup', name: 'Erste Sicherung' }),
    ], kinds)
    expect(groups.map((g) => g.source)).toEqual(['core', 'plugin:clamav', 'plugin:rclone', 'orphaned'])
    expect(groups[0].schedules.map((s) => s.id)).toEqual(['b1', 'b2'])
  })
  it('treats a kind that is unknown to the registry as orphaned even without the flag', () => {
    const groups = groupSchedules([schedule({ kind: 'plugin.unknown.x' })], kinds)
    expect(groups).toEqual([{ source: 'orphaned', schedules: [expect.objectContaining({ kind: 'plugin.unknown.x' })] }])
  })
  it('returns no groups for no schedules', () => {
    expect(groupSchedules([], kinds)).toEqual([])
  })
})

describe('kindOf / runState / runDuration', () => {
  it('looks up kinds', () => {
    expect(kindOf(kinds, 'core.backup')?.source).toBe('core')
    expect(kindOf(kinds, 'nope')).toBeUndefined()
  })
  it('classifies runs', () => {
    expect(runState(null)).toBe('none')
    expect(runState({ id: 'x', started: '2026-12-14T04:00:00Z', ok: null })).toBe('running')
    expect(runState({ id: 'x', started: '2026-12-14T04:00:00Z', ok: true })).toBe('success')
    expect(runState({ id: 'x', started: '2026-12-14T04:00:00Z', ok: false })).toBe('failed')
    expect(runState({ id: 'x', started: '2026-12-14T04:00:00Z', ok: false, skipped: true })).toBe('skipped')
  })
  it('computes durations in seconds', () => {
    expect(runDuration({ id: 'x', started: '2026-12-14T04:00:00Z', finished: '2026-12-14T04:01:30Z', ok: true })).toBe(90)
    expect(runDuration({ id: 'x', started: '2026-12-14T04:00:00Z', ok: null })).toBeUndefined()
    expect(runDuration({ id: 'x', started: 'garbage', finished: '2026-12-14T04:01:30Z', ok: true })).toBeUndefined()
  })
})
