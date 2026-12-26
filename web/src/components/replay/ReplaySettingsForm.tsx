import { fmt } from '@/lib/format'
import { useEffect, useState, type FormEvent } from 'react'

import { InfoTip } from '@/components/InfoTip'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Field, FieldDescription, FieldGroup, FieldLabel, FieldLegend, FieldSet } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import type { SiteSettings } from '@/lib/replay-api'
import { pagesSiteReplay } from '@/messages/pagesSiteReplay'

import { replayOffReason } from './off-reason'

function ReplayStatus({ settings }: { settings: SiteSettings }) {
  const t = pagesSiteReplay.settings
  const states = pagesSiteReplay.state
  const offReason = replayOffReason(settings)
  return (
    <Field>
      <FieldLabel>{t.effectiveRecording}</FieldLabel>
      <Badge className="self-start" variant={settings.enabled ? 'default' : 'secondary'}>{settings.enabled ? t.on : t.off}</Badge>
      <FieldDescription>{t.permission(settings.configured_enabled ? states.on : states.off, settings.instance_enabled ? states.on : states.off)}</FieldDescription>
      {settings.instance_enabled === false ? <FieldDescription>{t.instanceOff}</FieldDescription> : null}
      {settings.restrictions?.includes('project_replay_disabled') ? <FieldDescription>{t.projectNotOptedIn}</FieldDescription> : null}
      {offReason ? <FieldDescription>{offReason}</FieldDescription> : null}
      {settings.instance_enabled === undefined ? <FieldDescription>{t.policyUnavailable}</FieldDescription> : null}
      <FieldDescription>{t.requirements}</FieldDescription>
    </Field>
  )
}

const GIB = 1024 ** 3

/** Rounded down, so that the shown number is never above the maximum. Very small quotas keep their digits. */
function gib(bytes: number): string {
  const value = bytes / GIB
  return String(value < 0.01 ? value : Math.floor(value * 100) / 100)
}

function ConstraintNote({ setting, format = (value) => value }: { setting: SiteSettings['sample_rate']; format?: (value: number) => number | string }) {
  const t = pagesSiteReplay.settings
  return <>
    {setting.configured !== undefined ? <FieldDescription>{t.configuredEffective(format(setting.configured), format(setting.value))}</FieldDescription> : null}
    {setting.maximum !== undefined && setting.restriction === 'org_retention_capped'
      ? <FieldDescription>{t.organizationMaximum(setting.maximum)}</FieldDescription>
      : setting.maximum !== undefined ? <FieldDescription>{t.instanceMaximum(format(setting.maximum))}</FieldDescription> : null}
  </>
}

function ToggleField({
  checked,
  disabled,
  id,
  label,
  onCheckedChange,
}: {
  checked: boolean
  disabled?: boolean
  /** A fixed element id: the label is translated, so the id cannot be derived from it. */
  id: string
  label: string
  onCheckedChange: (checked: boolean) => void
}) {
  return (
    <Field data-disabled={disabled || undefined} orientation="horizontal">
      <FieldLabel htmlFor={id}>{label}</FieldLabel>
      <Switch
        id={id}
        aria-label={label}
        checked={checked}
        disabled={disabled}
        onCheckedChange={onCheckedChange}
      />
    </Field>
  )
}

export function ReplaySettingsForm({
  settings,
  saving,
  editable = true,
  onSave,
}: {
  settings: SiteSettings
  saving: boolean
  editable?: boolean
  onSave: (settings: SiteSettings) => void
}) {
  const t = pagesSiteReplay.settings
  const states = pagesSiteReplay.state
  const [draft, setDraft] = useState(settings)
  // The text of the field: the bytes only change when somebody edits it.
  const [quota, setQuota] = useState(gib(settings.quota_bytes.value))
  useEffect(() => { setDraft(settings); setQuota(gib(settings.quota_bytes.value)) }, [settings])

  function submit(event: FormEvent) {
    event.preventDefault()
    if (editable && !saving) onSave(draft)
  }

  const updateTrigger = (key: keyof Omit<SiteSettings['triggers'], 'url_patterns'>, value: boolean) =>
    setDraft((current) => ({ ...current, triggers: { ...current.triggers, [key]: value } }))

  return (
    <form onSubmit={submit}>
      <Card>
        <CardHeader>
          <CardTitle>{t.title} <InfoTip label={t.tipLabel}>{t.tip}</InfoTip></CardTitle>
        </CardHeader>
        <CardContent>
          <FieldGroup>
            <ReplayStatus settings={settings} />
            <ToggleField
              checked={draft.configured_enabled ?? false}
              disabled={!editable || saving || (settings.instance_enabled !== true && !draft.configured_enabled)}
              id="replay-enable-session-replay-for-this-project"
              label={t.enable}
              onCheckedChange={(configured_enabled) => setDraft((current) => ({ ...current, configured_enabled }))}
            />
            <Field data-disabled={draft.mask.locked || !editable || undefined}>
              <ToggleField
                checked={draft.mask.value}
                disabled={draft.mask.locked || !editable}
                id="replay-mask-page-content"
                label={t.mask}
                onCheckedChange={(value) => setDraft((current) => ({ ...current, mask: { ...current.mask, value } }))}
              />
              {settings.mask.configured !== undefined ? <FieldDescription>{t.maskingStatus(settings.mask.configured ? states.on : states.off, settings.mask.value ? states.on : states.off)}</FieldDescription> : null}
              {draft.mask.locked ? <FieldDescription>{t.maskRequired}</FieldDescription> : null}
            </Field>
            <Field data-disabled={!editable || saving || undefined}>
              <FieldLabel htmlFor="replay-sample-rate">{t.sampleRate}</FieldLabel>
              <Input
                id="replay-sample-rate"
                type="number"
                min={0}
                max={settings.sample_rate.maximum ?? 100}
                value={draft.sample_rate.value}
                disabled={!editable || saving}
                onChange={(event) => setDraft((current) => ({ ...current, sample_rate: { ...current.sample_rate, value: Number(event.target.value) } }))}
              />
              <ConstraintNote setting={settings.sample_rate} />
            </Field>
            <Field data-disabled={!editable || saving || undefined}>
              <FieldLabel htmlFor="replay-retention">{t.retention}</FieldLabel>
              <Input
                id="replay-retention"
                type="number"
                max={settings.retention_days.maximum ?? 365}
                min={1}
                value={draft.retention_days.value}
                disabled={!editable || saving}
                onChange={(event) => setDraft((current) => ({ ...current, retention_days: { ...current.retention_days, value: Number(event.target.value) } }))}
              />
              <ConstraintNote setting={settings.retention_days} />
            </Field>
            <Field data-disabled={!editable || saving || undefined}>
              <FieldLabel htmlFor="replay-quota">{t.quota}</FieldLabel>
              <Input
                id="replay-quota"
                type="number"
                max={settings.quota_bytes.maximum === undefined ? undefined : settings.quota_bytes.maximum / GIB}
                min={1 / GIB}
                step="any"
                required
                value={quota}
                disabled={!editable || saving}
                onChange={(event) => {
                  const text = event.target.value
                  setQuota(text)
                  setDraft((current) => ({ ...current, quota_bytes: { ...current.quota_bytes, value: Math.round(Number(text) * GIB) } }))
                }}
              />
              <ConstraintNote setting={settings.quota_bytes} format={fmt.bytes} />
            </Field>
            <FieldSet>
              <FieldLegend>{t.triggers}</FieldLegend>
              <FieldDescription>{t.triggersHint}</FieldDescription>
              <ToggleField checked={draft.triggers.error} disabled id="replay-javascript-errors" label={t.triggerError} onCheckedChange={(value) => updateTrigger('error', value)} />
              <ToggleField checked={draft.triggers.rage_click} disabled id="replay-rage-clicks" label={t.triggerRageClick} onCheckedChange={(value) => updateTrigger('rage_click', value)} />
              <ToggleField checked={draft.triggers.url} disabled id="replay-matching-urls" label={t.triggerUrl} onCheckedChange={(value) => updateTrigger('url', value)} />
              <ToggleField checked={draft.triggers.manual} disabled id="replay-manual-trigger" label={t.triggerManual} onCheckedChange={(value) => updateTrigger('manual', value)} />
            </FieldSet>
            <Field>
              <FieldLabel htmlFor="replay-url-patterns">{t.urlPatterns}</FieldLabel>
              <Textarea
                id="replay-url-patterns"
                disabled
                placeholder="/checkout/*"
                value={draft.triggers.url_patterns.join('\n')}
                onChange={(event) => setDraft((current) => ({
                  ...current,
                  triggers: { ...current.triggers, url_patterns: event.target.value.split('\n').map((value) => value.trim()).filter(Boolean) },
                }))}
              />
            </Field>
            <Field>
              <FieldLabel htmlFor="replay-consent">{t.consent}</FieldLabel>
              <select
                id="replay-consent"
                className="h-8 rounded-lg border border-input bg-transparent px-2.5 text-sm"
                disabled={!editable}
                value={draft.consent}
                onChange={(event) => setDraft((current) => ({ ...current, consent: event.target.value as SiteSettings['consent'] }))}
              >
                <option value="auto">{t.consentAuto}</option>
                <option value="always">{t.consentAlways}</option>
                <option value="never">{t.consentNever}</option>
              </select>
            </Field>
            {editable ? <Button disabled={saving} type="submit">{saving ? t.saving : t.save}</Button> : null}
          </FieldGroup>
        </CardContent>
      </Card>
    </form>
  )
}
