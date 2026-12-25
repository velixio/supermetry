import { useState } from 'react'

import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'

/**
 * A choice that is sent at once. A native select would send it with the first arrow key; here nothing is sent before an
 * option of the open list is chosen, so the letters that change a closed Select are off too.
 */
export function ActionSelect({ id, label, value, placeholder, options, disabled, busy = false, onChoose }: {
  /** For a visible label; `label` stays the spoken name. */
  id?: string
  label: string
  /** The option in force, or '' for a list of actions, which shows the placeholder. */
  value: string
  placeholder?: string
  options: { value: string; label: string }[]
  disabled?: boolean
  /** While a change is sent the list stays closed; a disabled button would lose the focus. */
  busy?: boolean
  onChoose: (value: string) => void
}) {
  const [open, setOpen] = useState(false)
  return (
    <Select open={open} onOpenChange={(next) => setOpen(next && !busy)} value={value} onValueChange={onChoose} disabled={disabled}>
      <SelectTrigger id={id} aria-label={label} aria-disabled={busy || undefined} className="max-w-full min-w-0 aria-disabled:opacity-50"
        onKeyDown={(event) => { if (event.key.length === 1 && event.key !== ' ' && !event.ctrlKey && !event.metaKey && !event.altKey) event.preventDefault() }}>
        <SelectValue placeholder={placeholder} />
      </SelectTrigger>
      <SelectContent position="popper" collisionPadding={8}>
        {options.map((option) => <SelectItem key={option.value} value={option.value} className="wrap-anywhere">{option.label}</SelectItem>)}
      </SelectContent>
    </Select>
  )
}
