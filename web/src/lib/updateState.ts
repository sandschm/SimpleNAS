// Pure helpers for the Update card: which phase means what, what the buttons may do.

export const RUNNING_PHASES: readonly string[] = [
  'downloading', 'verifying', 'staging', 'planning', 'backup', 'packages', 'binary', 'host', 'migrating', 'restarting',
]
export const TERMINAL_PHASES: readonly string[] = ['done', 'failed', 'upgrade_required', 'rolled_back']
export const KNOWN_PHASES: readonly string[] = ['idle', ...RUNNING_PHASES, ...TERMINAL_PHASES]

export type UpdatePhase = (typeof KNOWN_PHASES)[number]

export interface UpdateStatus {
  phase: string
  ok: boolean | null
  message?: string
  from?: string
  to?: string
  mode?: 'update' | 'upgrade' | 'rollback' | string
  started?: string | null
  updated?: string | null
  active?: boolean
  log?: string
}

export interface UpdateRelease {
  version: string
  published?: string
  notes?: string
  url?: string
  breaking?: boolean
  asset?: string
}

export interface UpdateView {
  current: string
  arch?: string
  source?: string
  repo?: string
  channel?: string
  check?: boolean
  auto_install?: boolean
  checked_at?: string | null
  check_error?: string | null
  latest?: UpdateRelease | null
  available?: boolean
  kind?: 'update' | 'upgrade' | null
  status?: UpdateStatus | null
  rollback_available?: boolean
}

/** i18n key for a phase (`update.phase.<phase>`), `update.phase.unknown` for anything unexpected. */
export function phaseLabelKey(phase: string | null | undefined): string {
  const p = (phase || '').trim()
  if (p === '') return 'update.phase.idle'
  return KNOWN_PHASES.includes(p) ? `update.phase.${p}` : 'update.phase.unknown'
}

/** A run is in progress: the transient unit exists or the phase is one of the working phases. */
export function isBusy(status: UpdateStatus | null | undefined): boolean {
  if (!status) return false
  if (status.active) return true
  return RUNNING_PHASES.includes(status.phase)
}

/** The last run ended (successfully or not) and nothing is running. */
export function isTerminal(status: UpdateStatus | null | undefined): boolean {
  if (!status || status.active) return false
  return TERMINAL_PHASES.includes(status.phase)
}

/** The progress/result area of the card should be visible. */
export function showsProgress(status: UpdateStatus | null | undefined): boolean {
  return isBusy(status) || isTerminal(status)
}

/** `done` is already reflected in the running daemon (current == to): nothing left to reload. */
export function isDoneApplied(view: UpdateView): boolean {
  const s = view.status
  return !!s && !s.active && s.phase === 'done' && !!s.to && s.to === view.current
}

/** The install button may be offered: a release is known, nothing runs. */
export function canInstall(view: UpdateView): boolean {
  if (!view.available || !view.latest || !view.latest.version) return false
  return !isBusy(view.status)
}

/** The install must go through the typed upgrade confirmation. */
export function needsUpgradeConfirm(view: UpdateView): boolean {
  return view.kind === 'upgrade' || !!view.latest?.breaking
}

/** Rollback may be offered. */
export function canRollback(view: UpdateView): boolean {
  return !!view.rollback_available && !isBusy(view.status)
}

/** Alert flavour for a terminal phase. */
export function resultKind(status: UpdateStatus | null | undefined): 'success' | 'danger' | 'warn' | null {
  if (!status || !isTerminal(status)) return null
  if (status.phase === 'done') return 'success'
  if (status.phase === 'failed') return 'danger'
  return 'warn'
}
