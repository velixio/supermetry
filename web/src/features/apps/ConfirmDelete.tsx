import type { ComponentProps } from 'react'

import { AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle, AlertDialogTrigger } from '@/components/ui/alert-dialog'
import { Button } from '@/components/ui/button'
import { uiAlerts } from '@/messages/uiAlerts'

/**
 * A delete button that asks first. It is not disabled while a deletion runs: that would lose the focus, which must come
 * back here if it fails. Call `keepFocus` when the deletion has worked, since the button is gone then.
 */
export function ConfirmDelete({ label, name, title, description, pending, onConfirm, ...button }: {
  label: string
  /** The name for screen readers, where the label alone does not say what is deleted. */
  name?: string
  title: string
  description: string
  pending: boolean
  onConfirm: () => void
} & Pick<ComponentProps<typeof Button>, 'variant' | 'size'>) {
  return (
    <AlertDialog>
      <AlertDialogTrigger asChild>
        <Button type="button" aria-label={name} aria-disabled={pending} onClick={(event) => { if (pending) event.preventDefault() }} {...button}>{label}</Button>
      </AlertDialogTrigger>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle className="wrap-anywhere">{title}</AlertDialogTitle>
          <AlertDialogDescription>{description}</AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel>{uiAlerts.common.cancel}</AlertDialogCancel>
          <AlertDialogAction onClick={onConfirm}>{uiAlerts.common.delete}</AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}
