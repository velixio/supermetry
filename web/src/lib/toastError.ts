import { toast } from 'sonner'

import { dataErrors } from '@/messages/dataErrors'

/** `onError` of a save whose control has no room for an error of its own, so it never fails silently. */
export function toastError(error: { name?: string; message?: string; detail?: string; title?: string; status?: number }) {
  // Stopped by a sign-out, not a failure.
  if (error.name === 'AbortError') return
  toast.error(error.message || error.detail || error.title || dataErrors.common.requestFailed(error.status ?? 0))
}
