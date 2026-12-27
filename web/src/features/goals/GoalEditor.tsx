import { useEffect, useState, type FormEvent } from 'react'
import { SeenValuePicker, type SuggestSource } from '@/features/onboarding/SeenValuePicker'

import { Button } from '@/components/ui/button'
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'

import type { Goal, GoalInput } from './types'
import { pagesReportGoals } from '@/messages/pagesReportGoals'

type GoalEditorProps = {
  goal?: Goal
  creating?: boolean
  pending: boolean
  onSave: (input: GoalInput) => void | Promise<void>
  onCancel?: () => void
  projectCurrency?: string
  currencyState?: 'unconfigured' | 'configured' | 'conflict'
  /** When set, page paths and event names already seen are offered next to the value field. */
  suggest?: SuggestSource
}

const emptyGoal: GoalInput = { kind: 'page', match: 'exact', value: '', name: '' }
export function GoalEditor({ goal, creating = !goal, pending, onSave, onCancel, projectCurrency, currencyState, suggest }: GoalEditorProps) {
  const [input, setInput] = useState<GoalInput>(goal ?? emptyGoal)
  const [error, setError] = useState('')

  useEffect(() => {
    setInput(goal ?? emptyGoal)
  }, [goal])

  const submit = (event: FormEvent) => {
    event.preventDefault()
    if (!input.name.trim() || !input.value.trim()) {
      setError(pagesReportGoals.editor.errors.nameAndValue)
      return
    }
    if (input.kind === 'scroll' && (!Number.isInteger(input.scroll_threshold) || input.scroll_threshold! < 1 || input.scroll_threshold! > 100)) {
      setError(pagesReportGoals.editor.errors.scrollThreshold)
      return
    }
    setError('')
    const normalized: GoalInput = {
      kind: input.kind,
      match: input.match,
      name: input.name.trim(),
      value: input.value.trim(),
      prop_key: input.prop_key,
      prop_value: input.prop_value,
    }
    if (input.kind === 'event' && input.currency) normalized.currency = input.currency
    if (input.kind === 'scroll') normalized.scroll_threshold = input.scroll_threshold
    void onSave(normalized)
  }

  return (
    <form className="flex max-w-2xl flex-col gap-4 rounded-lg bg-card p-4" onSubmit={submit}>
      <h2 className="font-medium">{creating ? pagesReportGoals.editor.createTitle : pagesReportGoals.editor.editTitle}</h2>
      <FieldGroup>
        <Field data-invalid={error !== '' && !input.name.trim()}>
          <FieldLabel htmlFor="goal-name">{pagesReportGoals.editor.name}</FieldLabel>
          <Input id="goal-name" aria-invalid={error !== '' && !input.name.trim()} value={input.name} onChange={(event) => setInput((current) => ({ ...current, name: event.target.value }))} />
        </Field>
        <Field>
          <FieldLabel htmlFor="goal-kind">{pagesReportGoals.editor.type}</FieldLabel>
          <select id="goal-kind" className="h-8 rounded-lg border border-input bg-background px-2 text-sm outline-none focus-visible:ring-3 focus-visible:ring-ring/50" value={input.kind} onChange={(event) => {
            const kind = event.target.value as GoalInput['kind']
            setInput((goal) => {
              // The editor does not show a property condition, so one left from another type could not be removed.
              const current = { ...goal, prop_key: undefined, prop_value: undefined }
              if (kind === 'event') return { ...current, kind, scroll_threshold: undefined }
              if (kind === 'scroll') return { ...current, kind, currency: undefined }
              return { ...current, kind, currency: undefined, scroll_threshold: undefined }
            })
          }}>
            <option value="page">{pagesReportGoals.editor.kinds.page}</option><option value="event">{pagesReportGoals.editor.kinds.event}</option><option value="scroll">{pagesReportGoals.editor.kinds.scroll}</option>
          </select>
        </Field>
        <Field>
          <FieldLabel htmlFor="goal-match">{pagesReportGoals.editor.match}</FieldLabel>
          <select id="goal-match" className="h-8 rounded-lg border border-input bg-background px-2 text-sm outline-none focus-visible:ring-3 focus-visible:ring-ring/50" value={input.match} onChange={(event) => setInput((current) => ({ ...current, match: event.target.value as GoalInput['match'] }))}>
            <option value="exact">{pagesReportGoals.editor.matches.exact}</option><option value="prefix">{pagesReportGoals.editor.matches.prefix}</option><option value="wildcard">{pagesReportGoals.editor.matches.wildcard}</option>
          </select>
        </Field>
        <Field data-invalid={error !== '' && !input.value.trim()}>
          <FieldLabel htmlFor="goal-value">{pagesReportGoals.editor.value}</FieldLabel>
          <Input id="goal-value" aria-invalid={error !== '' && !input.value.trim()} value={input.value} onChange={(event) => setInput((current) => ({ ...current, value: event.target.value }))} />
          {suggest && input.match !== 'wildcard' ? (
            <SeenValuePicker
              source={suggest}
              dimension={input.kind === 'event' ? 'event' : 'page'}
              query={input.value}
              onPick={(value) => setInput((current) => ({ ...current, value, name: current.name.trim() ? current.name : value }))}
            />
          ) : null}
        </Field>
        {input.kind === 'scroll' ? (
          <Field data-invalid={error !== '' && (!Number.isInteger(input.scroll_threshold) || input.scroll_threshold! < 1 || input.scroll_threshold! > 100)}>
            <FieldLabel htmlFor="goal-scroll-threshold">{pagesReportGoals.editor.scrollThreshold}</FieldLabel>
            <Input
              id="goal-scroll-threshold"
              aria-invalid={error !== '' && (!Number.isInteger(input.scroll_threshold) || input.scroll_threshold! < 1 || input.scroll_threshold! > 100)}
              max={100}
              min={1}
              required
              type="number"
              value={input.scroll_threshold ?? ''}
              onChange={(event) => setInput((current) => ({
                ...current,
                scroll_threshold: event.target.value === '' ? undefined : event.target.valueAsNumber,
              }))}
            />
            <FieldDescription>{pagesReportGoals.editor.scrollThresholdHelp}</FieldDescription>
          </Field>
        ) : null}
        {input.kind === 'event' ? (
          <Field>
            <label className="flex items-center gap-2 text-sm">
              <input
                aria-label={pagesReportGoals.editor.trackRevenue}
                type="checkbox"
                checked={Boolean(input.currency)}
                disabled={currencyState !== 'configured' && !input.currency}
                onChange={(event) => setInput((current) => ({
                  ...current,
                  currency: event.target.checked ? projectCurrency : undefined,
                }))}
              />
              {projectCurrency ? pagesReportGoals.editor.trackRevenueIn(projectCurrency) : pagesReportGoals.editor.trackRevenue}
            </label>
            <FieldDescription>
              {currencyState === 'conflict'
                ? pagesReportGoals.editor.currencyConflict
                : currencyState !== 'configured'
                  ? pagesReportGoals.editor.currencyUnconfigured
                  : goal?.currency && goal.currency !== projectCurrency
                    ? pagesReportGoals.editor.legacyCurrency(goal.currency)
                    : pagesReportGoals.editor.projectCurrency(String(projectCurrency))}
            </FieldDescription>
          </Field>
        ) : null}
      </FieldGroup>
      {error ? <FieldError>{error}</FieldError> : null}
      <div className="flex flex-wrap items-center gap-2">
        <Button disabled={pending} type="submit">{creating ? pagesReportGoals.editor.create : pagesReportGoals.editor.save}</Button>
        {onCancel ? <Button type="button" variant="ghost" onClick={onCancel}>{pagesReportGoals.editor.cancel}</Button> : null}
      </div>
    </form>
  )
}
