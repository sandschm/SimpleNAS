// Pure helpers for the schedules page and the per-project schedule control on the Docker page.
// No Vue imports: everything here is unit-tested with vitest in a plain Node environment.

import type { FieldSpec, LocalizedText } from './schemaForm'

/** A job kind as delivered by GET /api/v1/jobs. */
export interface JobKind {
  kind: string
  label?: LocalizedText
  description?: LocalizedText
  params?: FieldSpec[]
  source: string
}

export interface RunSummary {
  id: string
  started: string
  finished?: string
  ok: boolean | null
  message?: string
  skipped?: boolean
}

/** A schedule as delivered by the API. */
export interface Schedule {
  id: string
  name: string
  kind: string
  params?: Record<string, unknown> | null
  cron: string
  enabled: boolean
  timeout_minutes: number
  created: string
  updated: string
  last_run?: RunSummary | null
  next_run?: string | null
  orphaned: boolean
  running: boolean
}

export interface Run extends RunSummary {
  schedule_id: string
  kind: string
  trigger: 'cron' | 'manual' | string
  log?: string[]
}

/** The user-editable part of a schedule (POST/PUT body). Unknown fields are rejected by the backend. */
export interface ScheduleSpec {
  name: string
  kind: string
  params?: Record<string, unknown>
  cron: string
  enabled?: boolean
  timeout_minutes?: number
}

/** Job kind of the compose update job. */
export const COMPOSE_UPDATE_KIND = 'core.compose-update'

// ---------------------------------------------------------------------------------------------- cron presets

export type CronPreset = 'daily' | 'weekly' | 'monthly' | 'custom'

/** Preset expressions; the labels live in i18n under `schedules.preset.<id>`. */
export const CRON_PRESETS: { id: Exclude<CronPreset, 'custom'>; cron: string }[] = [
  { id: 'daily', cron: '0 4 * * *' }, // täglich 04:00
  { id: 'weekly', cron: '0 4 * * 0' }, // sonntags 04:00
  { id: 'monthly', cron: '0 4 1 * *' }, // am 1. um 04:00
]

export const DEFAULT_CRON = CRON_PRESETS[0].cron

/** Normalizes whitespace so "0  4 * * *" and "0 4 * * *" compare equal. */
export function normalizeCron(expr: string): string {
  return expr.trim().split(/\s+/).join(' ')
}

/** The preset matching `cron`, or `custom` when none does. */
export function presetFor(cron: string): CronPreset {
  const n = normalizeCron(cron)
  // The @descriptors the backend accepts map onto the same presets (different times though).
  if (n === '@daily') return 'daily'
  if (n === '@weekly') return 'weekly'
  if (n === '@monthly') return 'monthly'
  return CRON_PRESETS.find((p) => p.cron === n)?.id ?? 'custom'
}

/** Expression for a preset; `custom` keeps the current expression (or the default when empty). */
export function cronForPreset(preset: CronPreset, current = ''): string {
  if (preset === 'custom') return current.trim() || DEFAULT_CRON
  return CRON_PRESETS.find((p) => p.id === preset)!.cron
}

/**
 * Light client-side check so an obviously broken expression is caught before the request
 * (the backend parses it for real): five fields of cron characters, or an allowed @descriptor.
 */
export function cronLooksValid(expr: string): boolean {
  const n = normalizeCron(expr)
  if (!n) return false
  if (n.startsWith('@')) return ['@hourly', '@daily', '@weekly', '@monthly', '@yearly'].includes(n)
  const fields = n.split(' ')
  return fields.length === 5 && fields.every((f) => /^[\dA-Za-z*,\-/?#LW]+$/.test(f))
}

// ---------------------------------------------------------------------------------------------- schedules

/** Builds the PUT/POST body from a schedule, keeping only the fields the backend accepts. */
export function toSpec(s: Schedule): ScheduleSpec {
  const spec: ScheduleSpec = { name: s.name, kind: s.kind, cron: s.cron, enabled: s.enabled, timeout_minutes: s.timeout_minutes }
  if (s.params && Object.keys(s.params).length) spec.params = { ...s.params }
  return spec
}

/** The schedule of kind core.compose-update for one compose project, if any. */
export function composeScheduleFor(schedules: Schedule[], project: string): Schedule | undefined {
  return schedules.find((s) => s.kind === COMPOSE_UPDATE_KIND && (s.params as any)?.project === project)
}

/** Spec for a new or edited compose update schedule of `project`. */
export function composeScheduleSpec(project: string, cron: string, opts: { prune?: boolean; enabled?: boolean; name?: string } = {}): ScheduleSpec {
  return {
    name: opts.name || `Compose: ${project}`,
    kind: COMPOSE_UPDATE_KIND,
    params: { project, prune: !!opts.prune },
    cron: normalizeCron(cron),
    enabled: opts.enabled ?? true,
  }
}

export interface ScheduleGroup {
  /** `core` or `plugin:<id>`; `orphaned` collects schedules whose kind is not registered. */
  source: string
  schedules: Schedule[]
}

/**
 * Groups schedules by the source of their kind (core first, then plugins alphabetically,
 * orphaned last); within a group they are sorted by name.
 */
export function groupSchedules(schedules: Schedule[], kinds: JobKind[]): ScheduleGroup[] {
  const sourceOf = new Map(kinds.map((k) => [k.kind, k.source]))
  const groups = new Map<string, Schedule[]>()
  for (const s of schedules) {
    const src = s.orphaned ? 'orphaned' : sourceOf.get(s.kind) || 'orphaned'
    if (!groups.has(src)) groups.set(src, [])
    groups.get(src)!.push(s)
  }
  const order = (a: string) => (a === 'core' ? 0 : a === 'orphaned' ? 2 : 1)
  return [...groups.entries()]
    .sort(([a], [b]) => order(a) - order(b) || a.localeCompare(b))
    .map(([source, list]) => ({ source, schedules: [...list].sort((a, b) => a.name.localeCompare(b.name)) }))
}

/** The job kind of a schedule (undefined for orphaned ones). */
export function kindOf(kinds: JobKind[], kind: string): JobKind | undefined {
  return kinds.find((k) => k.kind === kind)
}

export type RunState = 'running' | 'success' | 'failed' | 'skipped' | 'none'

/** State of a run (or a schedule's last run) for badges. */
export function runState(run?: RunSummary | null): RunState {
  if (!run) return 'none'
  if (run.ok === null || run.ok === undefined) return 'running'
  if (run.skipped) return 'skipped'
  return run.ok ? 'success' : 'failed'
}

/** Duration of a run in seconds (undefined while running or without timestamps). */
export function runDuration(run?: RunSummary | null): number | undefined {
  if (!run?.started || !run.finished) return undefined
  const a = Date.parse(run.started)
  const b = Date.parse(run.finished)
  if (isNaN(a) || isNaN(b) || b < a) return undefined
  return Math.round((b - a) / 1000)
}

/** Timeout default used by the backend when the field is 0. */
export const DEFAULT_TIMEOUT_MINUTES = 120
