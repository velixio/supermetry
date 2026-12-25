import { useEffect, useRef, useState, type ComponentProps } from 'react'

import { FieldDescription, FieldError } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { incompleteTime, readLocalTime } from '@/lib/localTime'
import { uiFlows } from '@/messages/uiFlows'

type Props = Omit<ComponentProps<typeof Input>, 'id' | 'type' | 'max' | 'value' | 'onChange' | 'onKeyUp' | 'onBlur' | 'onInvalid' | 'ref'> & {
  id: string
  /** What the input shows, or `incompleteTime`. */
  value: string
  onChange: (value: string) => void
  /** The zone whose clocks the time is read on; the caller reads the value with it too (readLocalTime). */
  zone: string
  /** The value is the stored one, which may be the second of two equal times. */
  unchanged?: boolean
}

/**
 * A date and time in a zone. The form is not sent with a time that the clocks skip or that is not complete; of a time
 * that comes twice the first counts, and a note says so. The note stands below the input, so use a label with
 * `htmlFor`, not one around it.
 */
export function LocalTimeInput({ id, value, onChange, zone, unchanged = false, 'aria-describedby': describedBy, ...props }: Props) {
  const input = useRef<HTMLInputElement>(null)
  // Half a date is no fault while someone types it: its error waits until the field is left or the form is sent.
  const [typing, setTyping] = useState(false)
  const time = readLocalTime(value, zone)
  const fault = 'error' in time && !unchanged ? time.error : undefined
  const error = fault === 'skipped' ? uiFlows.common.timeSkipped : fault ? uiFlows.common.timeUnreadable : ''
  const shown = fault === 'unreadable' && typing ? '' : error
  const note = 'twice' in time && time.twice && !unchanged ? uiFlows.common.timeTwice : ''
  useEffect(() => input.current?.setCustomValidity(error), [error])
  const report = (stillTyping: boolean) => {
    const node = input.current!
    const next = node.validity.badInput ? incompleteTime : node.value
    // Keys such as Enter, Tab and Shift change nothing and are no typing.
    if (!stillTyping || next !== value) setTyping(stillTyping)
    if (next !== value) onChange(next)
  }
  return (
    <>
      {/* With a maximum, browsers take only four digits for the year. Between empty and half filled in they send no input event, so the keys count too. */}
      <Input
        {...props} id={id} ref={input} type="datetime-local" max="9999-12-31T23:59" value={value === incompleteTime ? '' : value}
        aria-invalid={shown !== '' || undefined} aria-describedby={[shown || note ? `${id}-note` : '', describedBy].filter(Boolean).join(' ') || undefined}
        onBlur={() => report(false)} onChange={() => report(true)} onInvalid={() => report(false)} onKeyUp={() => report(true)}
      />
      {shown ? <FieldError id={`${id}-note`}>{shown}</FieldError> : null}
      {note ? <FieldDescription id={`${id}-note`} role="status">{note}</FieldDescription> : null}
    </>
  )
}
