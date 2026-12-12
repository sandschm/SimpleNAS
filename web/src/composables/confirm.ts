import { reactive } from 'vue'

export interface ConfirmOptions {
  title: string
  message?: string
  confirmText?: string
  cancelText?: string
  danger?: boolean
  /** Require the user to type this text before confirming. */
  typeToConfirm?: string
  /** Optional checkbox shown in the dialog; its value is returned. */
  checkbox?: string
}

interface Pending extends ConfirmOptions {
  resolve: (v: { ok: boolean; checked: boolean }) => void
}

export const confirmState = reactive({ current: null as Pending | null })

export function confirmDialog(opts: ConfirmOptions): Promise<{ ok: boolean; checked: boolean }> {
  return new Promise((resolve) => {
    confirmState.current = { ...opts, resolve }
  })
}

export function resolveConfirm(ok: boolean, checked = false) {
  confirmState.current?.resolve({ ok, checked })
  confirmState.current = null
}
