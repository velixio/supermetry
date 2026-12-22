import { useEffect, useId, useRef, useState } from 'react'

import { Button } from '@/components/ui/button'
import { Field, FieldDescription, FieldError, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { secondFactor } from '@/messages/secondFactor'

const name = 'totp_code'

/** The code typed into a SecondFactorField of this form, without spaces; '' when there is none. */
export const secondFactorCode = (form: HTMLFormElement) => String(new FormData(form).get(name) ?? '').replace(/\s+/g, '')

/**
 * Asks for the second factor: a six-digit app code, or a recovery code after a click. The form must
 * validate (no noValidate), and reads the value with secondFactorCode.
 */
export function SecondFactorField({ required = true, autoFocus = false, note, onSwitch }: {
  required?: boolean
  /** Focus the field when it appears, for a step that replaces or extends the form. */
  autoFocus?: boolean
  /** More about this field, after the hint. */
  note?: string
  /** Called on a change between app and recovery code: clear the error of the last attempt. */
  onSwitch?: () => void
}) {
  const id = useId()
  const input = useRef<HTMLInputElement>(null)
  const moveFocus = useRef(autoFocus)
  const [recovery, setRecovery] = useState(false)
  const [invalid, setInvalid] = useState(false)
  const t = secondFactor

  useEffect(() => {
    if (moveFocus.current) input.current?.focus()
    moveFocus.current = false
  }, [recovery])

  return (
    <Field data-invalid={invalid || undefined}>
      <FieldLabel htmlFor={id}>{recovery ? t.recoveryLabel : t.label}</FieldLabel>
      <Input
        key={String(recovery)}
        ref={input}
        id={id}
        name={name}
        inputMode={recovery ? 'text' : 'numeric'}
        autoComplete={recovery ? 'off' : 'one-time-code'}
        autoCapitalize="none"
        spellCheck={false}
        // Spaces are fine around and between the characters, but not on their own.
        pattern={recovery ? '.*\\S.*' : '\\s*([0-9]\\s*){6}'}
        required={required}
        aria-invalid={invalid || undefined}
        aria-describedby={invalid ? `${id}-hint ${id}-error` : `${id}-hint`}
        onChange={() => setInvalid(false)}
        onInvalid={(event) => {
          // Say it in the page, in the user's language, instead of in the browser's bubble.
          event.preventDefault()
          setInvalid(true)
          event.currentTarget.focus()
        }}
      />
      <FieldDescription id={`${id}-hint`}>{recovery ? t.recoveryHint : t.hint}{note ? ` ${note}` : null}</FieldDescription>
      {invalid ? <FieldError id={`${id}-error`}>{recovery ? t.recoveryInvalid : t.invalid}</FieldError> : null}
      <div>
        <Button
          type="button"
          variant="link"
          size="xs"
          className="px-0 text-sm font-normal underline"
          onClick={() => {
            moveFocus.current = true
            setInvalid(false)
            setRecovery(!recovery)
            onSwitch?.()
          }}
        >
          {recovery ? t.useApp : t.useRecovery}
        </Button>
      </div>
    </Field>
  )
}
