import { reactive } from 'vue'

export interface Toast {
  id: number
  kind: 'success' | 'error' | 'info' | 'warning'
  text: string
}

const state = reactive({ items: [] as Toast[] })
let seq = 1

function push(kind: Toast['kind'], text: string, ms = 4500) {
  const id = seq++
  state.items.push({ id, kind, text })
  setTimeout(() => dismiss(id), ms)
}

export function dismiss(id: number) {
  const i = state.items.findIndex((t) => t.id === id)
  if (i >= 0) state.items.splice(i, 1)
}

export const toast = {
  items: state.items,
  success: (t: string) => push('success', t),
  error: (t: string) => push('error', t, 7000),
  info: (t: string) => push('info', t),
  warning: (t: string) => push('warning', t, 6000),
}

/** Formats an error (ApiError or generic) into a readable message. */
export function errText(e: any): string {
  if (!e) return 'Unknown error'
  if (typeof e === 'string') return e
  return e.message || String(e)
}
