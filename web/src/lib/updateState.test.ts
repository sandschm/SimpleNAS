import { describe, expect, it } from 'vitest'
import {
  canInstall, canRollback, isBusy, isDoneApplied, isTerminal, KNOWN_PHASES, needsUpgradeConfirm, phaseLabelKey, resultKind, RUNNING_PHASES,
  showsProgress, TERMINAL_PHASES, type UpdateStatus, type UpdateView,
} from './updateState'

const status = (phase: string, extra: Partial<UpdateStatus> = {}): UpdateStatus => ({ phase, ok: null, ...extra })
const view = (extra: Partial<UpdateView> = {}): UpdateView => ({
  current: 'v0.2.0', available: true, kind: 'update',
  latest: { version: 'v0.3.0', breaking: false }, status: status('idle'), rollback_available: false, ...extra,
})

describe('phaseLabelKey', () => {
  it.each(KNOWN_PHASES.map((p) => [p, `update.phase.${p}`]))('%s → %s', (phase, key) => {
    expect(phaseLabelKey(phase)).toBe(key)
  })
  it.each([['', 'update.phase.idle'], [null, 'update.phase.idle'], [undefined, 'update.phase.idle'], ['bogus', 'update.phase.unknown'], ['  done  ', 'update.phase.done']])(
    '%j → %s', (phase, key) => expect(phaseLabelKey(phase as any)).toBe(key),
  )
})

describe('isBusy / isTerminal / showsProgress', () => {
  it.each(RUNNING_PHASES.map((p) => [p]))('%s is busy, not terminal', (p) => {
    expect(isBusy(status(p))).toBe(true)
    expect(isTerminal(status(p))).toBe(false)
    expect(showsProgress(status(p))).toBe(true)
  })
  it.each(TERMINAL_PHASES.map((p) => [p]))('%s is terminal, not busy', (p) => {
    expect(isBusy(status(p))).toBe(false)
    expect(isTerminal(status(p))).toBe(true)
    expect(showsProgress(status(p))).toBe(true)
  })
  it('idle is neither', () => {
    expect(isBusy(status('idle'))).toBe(false)
    expect(isTerminal(status('idle'))).toBe(false)
    expect(showsProgress(status('idle'))).toBe(false)
    expect(isBusy(null)).toBe(false)
    expect(isTerminal(undefined)).toBe(false)
  })
  it('active overrides the phase', () => {
    expect(isBusy(status('done', { active: true }))).toBe(true)
    expect(isTerminal(status('done', { active: true }))).toBe(false)
    expect(isBusy(status('idle', { active: true }))).toBe(true)
  })
})

describe('resultKind', () => {
  it.each([['done', 'success'], ['failed', 'danger'], ['rolled_back', 'warn'], ['upgrade_required', 'warn'], ['idle', null], ['migrating', null]])(
    '%s → %j', (phase, kind) => expect(resultKind(status(phase))).toBe(kind),
  )
  it('is null while active', () => {
    expect(resultKind(status('done', { active: true }))).toBeNull()
  })
})

describe('isDoneApplied', () => {
  it('is true once the daemon reports the target version', () => {
    expect(isDoneApplied(view({ current: 'v0.3.0', status: status('done', { to: 'v0.3.0' }) }))).toBe(true)
  })
  it.each([
    ['still old version', view({ current: 'v0.2.0', status: status('done', { to: 'v0.3.0' }) })],
    ['active', view({ current: 'v0.3.0', status: status('done', { to: 'v0.3.0', active: true }) })],
    ['failed', view({ current: 'v0.3.0', status: status('failed', { to: 'v0.3.0' }) })],
    ['no target', view({ current: 'v0.3.0', status: status('done') })],
    ['no status', view({ status: null })],
  ])('%s → false', (_n, v) => expect(isDoneApplied(v)).toBe(false))
})

describe('canInstall', () => {
  it('needs an available release and an idle runner', () => {
    expect(canInstall(view())).toBe(true)
  })
  it.each([
    ['not available', view({ available: false })],
    ['no latest', view({ latest: null })],
    ['empty version', view({ latest: { version: '' } })],
    ...RUNNING_PHASES.map((p) => [`busy: ${p}`, view({ status: status(p) })] as [string, UpdateView]),
    ['active flag', view({ status: status('idle', { active: true }) })],
  ])('%s → false', (_n, v) => expect(canInstall(v)).toBe(false))
  it.each(TERMINAL_PHASES.map((p) => [p]))('terminal %s allows a new install', (p) => {
    expect(canInstall(view({ status: status(p) }))).toBe(true)
  })
})

describe('needsUpgradeConfirm', () => {
  it.each([
    ['kind update, not breaking', view(), false],
    ['kind upgrade', view({ kind: 'upgrade' }), true],
    ['breaking release', view({ latest: { version: 'v1.0.0', breaking: true } }), true],
    ['kind null', view({ kind: null }), false],
    ['no latest', view({ latest: null }), false],
  ])('%s → %j', (_n, v, expected) => expect(needsUpgradeConfirm(v)).toBe(expected))
})

describe('canRollback', () => {
  it.each([
    ['available, idle', view({ rollback_available: true }), true],
    ['not available', view({ rollback_available: false }), false],
    ['available, busy', view({ rollback_available: true, status: status('binary') }), false],
    ['available, after failed', view({ rollback_available: true, status: status('failed') }), true],
  ])('%s → %j', (_n, v, expected) => expect(canRollback(v)).toBe(expected))
})
