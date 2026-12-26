import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState, type FormEvent } from 'react'

import { LocalTimeInput } from '@/components/LocalTimeInput'
import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { OtherZone } from '@/components/TimesIn'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel, FieldLegend, FieldSet } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { uiAlerts as t } from '@/messages/uiAlerts'
import { type AlertRule, useAlerts } from '@/features/settings/alertsApi'
import { privateRequest } from '@/features/settings/privateApi'
import type { components } from '@/lib/api.gen'
import { knownZone } from '@/lib/format'
import { incompleteTime, readLocalTime } from '@/lib/localTime'

import { CheckField, selectClass } from './fieldBits'
import { formatInZone, nextOccurrences } from './maintenance'

export type AlertSilence = components['schemas']['AlertSilence']
type SilenceInput = components['schemas']['AlertSilenceInput']

const base = (siteId: number) => `/api/private/sites/${siteId}/alert-silences`
const dayKeys = ['sun', 'mon', 'tue', 'wed', 'thu', 'fri', 'sat'] as const
const dayName = (index: number) => t.silences.days[dayKeys[index]]
const keyOf = (siteId: number) => ['sites', siteId, 'alert-silences'] as const

export function useSilences(siteId: number, orgId: number) {
  return useQuery({ queryKey: keyOf(siteId), queryFn: () => privateRequest<{ data: AlertSilence[] }>('GET', base(siteId), { orgId }) })
}

export function describeSilence(s: AlertSilence, timezone: string): string {
  if (s.kind === 'silence') return t.silences.oneOff(formatInZone(new Date(s.starts_at), timezone), s.ends_at ? formatInZone(new Date(s.ends_at), timezone) : t.silences.furtherNotice)
  const when = (s.weekdays ?? []).map(dayName).join(', ')
  return t.silences.recurring(when, s.start_time ?? '', s.duration_minutes ?? 0, s.tz ?? '')
}

export function SilencesPage({ siteId, orgId, siteTimezone, canEdit }: { siteId: number; orgId: number; siteTimezone: string; canEdit: boolean }) {
  const silences = useSilences(siteId, orgId)
  const alerts = useAlerts(siteId, orgId)
  const client = useQueryClient()
  const refresh = () => client.invalidateQueries({ queryKey: keyOf(siteId) })
  const create = useMutation({ mutationFn: (input: SilenceInput) => privateRequest<AlertSilence>('POST', base(siteId), { orgId, body: input }), onSuccess: refresh })
  const remove = useMutation({ mutationFn: (id: number) => privateRequest<void>('DELETE', `${base(siteId)}/${id}`, { orgId }), onSuccess: refresh })
  const rules = (alerts.data?.data ?? []).filter((a) => a.kind === 'app_rule')
  const items = silences.data?.data ?? []
  const failure = silences.error ?? remove.error

  return (
    <PageContainer width="narrow">
      <PageHeader title={t.silences.title} description={t.silences.description} />
      {failure ? <p role="alert" className="text-sm text-destructive">{failure.message}</p> : null}
      {silences.data && items.length === 0 ? <p className="rounded-lg bg-card p-5 text-sm text-muted-foreground">{t.silences.empty}</p> : null}
      {/* A maintenance window names the zone of its own. */}
      {items.some((s) => s.kind === 'silence') ? <OtherZone timeZone={siteTimezone} /> : null}
      <ul aria-label={t.silences.title} className="flex flex-col gap-3">
        {items.map((s) => (
          <li className="flex flex-wrap items-center justify-between gap-3 rounded-lg bg-card p-4" key={s.id}>
            <div className="min-w-0">
              <div className="flex flex-wrap items-center gap-2">
                <Badge variant="secondary">{s.kind === 'silence' ? t.silences.silence : t.silences.maintenance}</Badge>
                <span className="font-medium">{s.alert_id ? (rules.find((r) => r.id === s.alert_id)?.name ?? t.silences.rule(s.alert_id)) : t.silences.allRules}</span>
              </div>
              <p className="text-sm text-muted-foreground">{describeSilence(s, siteTimezone)}{s.reason ? ` · ${s.reason}` : ''}</p>
            </div>
            {canEdit ? <Button variant="outline" disabled={remove.isPending} onClick={() => remove.mutate(s.id)}>{t.common.delete}</Button> : null}
          </li>
        ))}
      </ul>
      {canEdit ? <SilenceForm rules={rules} siteTimezone={siteTimezone} error={create.error} pending={create.isPending} onCreate={(input) => create.mutateAsync(input).then(() => undefined)} /> : null}
    </PageContainer>
  )
}

function SilenceForm({ rules, siteTimezone, error, pending, onCreate }: {
  rules: AlertRule[]
  siteTimezone: string
  error: Error | null
  pending: boolean
  onCreate: (input: SilenceInput) => Promise<void>
}) {
  const [kind, setKind] = useState<'silence' | 'maintenance'>('silence')
  const [alertId, setAlertId] = useState('')
  const [starts, setStarts] = useState('')
  const [ends, setEnds] = useState('')
  const [weekdays, setWeekdays] = useState<number[]>([0])
  const [startTime, setStartTime] = useState('02:00')
  const [duration, setDuration] = useState(120)
  const [tz, setTz] = useState(siteTimezone)
  const [reason, setReason] = useState('')
  // Until the zone of a window is typed in full, the date is read in the zone of the project.
  const projectZone = knownZone(siteTimezone)
  const windowZone = knownZone(tz) === tz ? tz : projectZone
  const preview = kind === 'maintenance' ? safePreview(weekdays, startTime, duration, tz) : []

  function changeKind(next: 'silence' | 'maintenance') {
    setKind(next)
    // The other type has fields of its own, and they cannot show half a date.
    const complete = (value: string) => (value === incompleteTime ? '' : value)
    setStarts(complete)
    setEnds(complete)
  }

  function submit(event: FormEvent) {
    event.preventDefault()
    const input: SilenceInput = { kind, reason, ...(alertId ? { alert_id: Number(alertId) } : {}) }
    if (kind === 'silence') {
      const start = readLocalTime(starts, projectZone)
      const end = readLocalTime(ends, projectZone)
      if ('error' in start || 'error' in end || !end.iso) return
      Object.assign(input, { starts_at: start.iso ?? undefined, ends_at: end.iso })
    } else {
      const until = readLocalTime(ends, windowZone)
      if ('error' in until) return
      Object.assign(input, { weekdays, start_time: startTime, duration_minutes: duration, tz, ...(until.iso ? { ends_at: until.iso } : {}) })
    }
    void onCreate(input).catch(() => undefined)
  }

  return (
    <form aria-label={t.silences.form} className="flex flex-col gap-4 rounded-lg bg-card p-4" onSubmit={submit}>
      <FieldGroup>
        <FieldLegend>{t.silences.form}</FieldLegend>
        <div className="grid gap-3 sm:grid-cols-2">
          <Field>
            <FieldLabel htmlFor="silence-kind">{t.silences.type}</FieldLabel>
            <select id="silence-kind" className={selectClass} value={kind} onChange={(e) => changeKind(e.target.value as 'silence' | 'maintenance')}>
              <option value="silence">{t.silences.typeSilence}</option><option value="maintenance">{t.silences.typeMaintenance}</option>
            </select>
          </Field>
          <Field>
            <FieldLabel htmlFor="silence-alert">{t.silences.appliesTo}</FieldLabel>
            <select id="silence-alert" className={selectClass} value={alertId} onChange={(e) => setAlertId(e.target.value)}>
              <option value="">{t.silences.allRules}</option>
              {rules.map((rule) => <option key={rule.id} value={rule.id}>{rule.name}</option>)}
            </select>
          </Field>
        </div>
        {kind === 'silence' ? (
          <div className="grid gap-3 sm:grid-cols-2">
            <Field className="has-aria-invalid:text-destructive">
              <FieldLabel htmlFor="silence-starts">{t.silences.starts}</FieldLabel>
              <LocalTimeInput id="silence-starts" value={starts} zone={projectZone} onChange={setStarts} />
            </Field>
            <Field className="has-aria-invalid:text-destructive">
              <FieldLabel htmlFor="silence-ends">{t.silences.ends}</FieldLabel>
              <LocalTimeInput id="silence-ends" required value={ends} zone={projectZone} onChange={setEnds} />
            </Field>
            <FieldDescription className="sm:col-span-2">{t.silences.zoneNote(projectZone)}</FieldDescription>
          </div>
        ) : (
          <>
            <FieldSet>
              <FieldLegend variant="label">{t.silences.daysLegend}</FieldLegend>
              <div className="flex flex-wrap gap-x-4">
                {dayKeys.map((day, index) => (
                  <CheckField key={day} id={`silence-day-${index}`} label={dayName(index)} checked={weekdays.includes(index)}
                    onChange={(checked) => setWeekdays((list) => (checked ? [...list, index].sort() : list.filter((d) => d !== index)))} />
                ))}
              </div>
            </FieldSet>
            <div className="grid gap-3 sm:grid-cols-3">
              <Field>
                <FieldLabel htmlFor="silence-time">{t.silences.startsAt}</FieldLabel>
                <Input id="silence-time" required type="time" value={startTime} onChange={(e) => setStartTime(e.target.value)} />
              </Field>
              <Field>
                <FieldLabel htmlFor="silence-duration">{t.silences.duration}</FieldLabel>
                <Input id="silence-duration" required min={1} max={1440} type="number" value={duration} onChange={(e) => setDuration(Number(e.target.value))} />
              </Field>
              <Field>
                <FieldLabel htmlFor="silence-tz">{t.silences.tz}</FieldLabel>
                <Input id="silence-tz" required value={tz} onChange={(e) => setTz(e.target.value)} />
              </Field>
            </div>
            <Field className="has-aria-invalid:text-destructive">
              <FieldLabel htmlFor="silence-until">{t.silences.until}</FieldLabel>
              <LocalTimeInput id="silence-until" aria-describedby="silence-until-zone" value={ends} zone={windowZone} onChange={setEnds} />
              <FieldDescription id="silence-until-zone">{t.silences.tz} · <bdi>{windowZone}</bdi></FieldDescription>
            </Field>
            <div aria-label={t.silences.next} role="status" className="rounded-lg bg-muted/40 p-3 text-sm">
              <p className="font-medium">{t.silences.nextTz(tz)}</p>
              {preview.length === 0 ? <p className="text-muted-foreground">{t.silences.nextEmpty}</p> : (
                <ul>{preview.map((o) => <li key={o.start.toISOString()}>{formatInZone(o.start, tz)} {t.silences.to} {formatInZone(o.end, tz)}</li>)}</ul>
              )}
            </div>
          </>
        )}
        <Field>
          <FieldLabel htmlFor="silence-reason">{t.silences.reason}</FieldLabel>
          <Input id="silence-reason" maxLength={200} value={reason} onChange={(e) => setReason(e.target.value)} />
          <FieldDescription>{t.silences.reasonNote}</FieldDescription>
        </Field>
      </FieldGroup>
      <FieldError>{error?.message}</FieldError>
      <div><Button type="submit" disabled={pending}>{t.silences.submit}</Button></div>
    </form>
  )
}

function safePreview(weekdays: number[], startTime: string, duration: number, tz: string) {
  try {
    return nextOccurrences(weekdays, startTime, duration, tz, new Date())
  } catch {
    return []
  }
}
