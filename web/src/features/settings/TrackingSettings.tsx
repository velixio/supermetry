import { uiFlows } from '@/messages/uiFlows'
import { pagesSettingsTracking } from '@/messages/pagesSettingsTracking'
import { useEffect, useMemo, useState, type FormEvent } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { CheckIcon, CopyIcon } from 'lucide-react'

import type { Role } from '@/components/Sidebar'
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
  FieldTitle,
} from '@/components/ui/field'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { getSite, updateSite } from '@/features/sites/api'
import type { SiteUpdate, TrackerSettings as TrackerSettingsValue } from '@/features/sites/types'
import { copyText } from '@/lib/clipboard'

type TrackerKey = keyof TrackerSettingsValue

// Labels and help texts are in pagesSettingsTracking.tracker.controls, read when rendering.
const controls: Array<{ key: keyof typeof pagesSettingsTracking.tracker.controls & TrackerKey }> = [
  { key: 'outbound' },
  { key: 'downloads' },
  { key: 'forms' },
  { key: 'vitals' },
  { key: 'not_found' },
  { key: 'hash' },
  { key: 'clicks' },
]

function changedFields(
  original: TrackerSettingsValue,
  current: TrackerSettingsValue,
): Partial<TrackerSettingsValue> {
  const changed: Partial<TrackerSettingsValue> = {}
  for (const { key } of controls) {
    if (current[key] !== original[key]) changed[key] = current[key]
  }
  return changed
}

function blockedReferrerLines(value: string) {
  return value
    .split('\n')
    .map((line) => line.trim())
    .filter(Boolean)
}

export function TrackingSettings({
  orgId,
  role,
  siteId,
}: {
  orgId: number
  role: Role
  siteId: number
}) {
  const canManage = role === 'owner' || role === 'admin'
  if (!canManage) return null
  return <TrackingSettingsForm orgId={orgId} siteId={siteId} />
}

function TrackingSettingsForm({ orgId, siteId }: { orgId: number; siteId: number }) {
  const queryClient = useQueryClient()
  const [settings, setSettings] = useState<TrackerSettingsValue | null>(null)
  const [savedSettings, setSavedSettings] = useState<TrackerSettingsValue | null>(null)
  const [strictOrigin, setStrictOrigin] = useState(false)
  const [savedStrictOrigin, setSavedStrictOrigin] = useState(false)
  const [blockedReferrers, setBlockedReferrers] = useState('')
  const [savedBlockedReferrers, setSavedBlockedReferrers] = useState('')
  const [copied, setCopied] = useState<'yes' | 'manual' | null>(null)
  const site = useQuery({
    queryKey: ['site', siteId],
    queryFn: () => getSite(siteId, orgId),
  })

  useEffect(() => {
    if (!site.data?.tracker) return
    setSettings(site.data.tracker)
    setSavedSettings(site.data.tracker)
    setStrictOrigin(site.data.strict_origin ?? false)
    setSavedStrictOrigin(site.data.strict_origin ?? false)
    const blocked = (site.data.blocked_referrers ?? []).join('\n')
    setBlockedReferrers(blocked)
    setSavedBlockedReferrers(blocked)
  }, [site.data])

  const changes = useMemo(() => {
    const result: SiteUpdate = {}
    if (settings && savedSettings) {
      const tracker = changedFields(savedSettings, settings)
      if (Object.keys(tracker).length > 0) result.tracker = tracker
    }
    if (strictOrigin !== savedStrictOrigin) result.strict_origin = strictOrigin
    if (blockedReferrers !== savedBlockedReferrers) {
      result.blocked_referrers = blockedReferrerLines(blockedReferrers)
    }
    return result
  }, [blockedReferrers, savedBlockedReferrers, savedSettings, savedStrictOrigin, settings, strictOrigin])
  const dirty = Object.keys(changes).length > 0
  const save = useMutation({
    mutationFn: (body: SiteUpdate) => updateSite(siteId, orgId, body),
    onSuccess: (value) => {
      queryClient.setQueryData(['site', siteId], value)
      if (value.tracker) {
        setSettings(value.tracker)
        setSavedSettings(value.tracker)
      }
      setStrictOrigin(value.strict_origin ?? false)
      setSavedStrictOrigin(value.strict_origin ?? false)
      const blocked = (value.blocked_referrers ?? []).join('\n')
      setBlockedReferrers(blocked)
      setSavedBlockedReferrers(blocked)
    },
  })

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (dirty) save.mutate(changes)
  }

  async function copyURL() {
    if (!site.data?.tracker_url) return
    setCopied((await copyText(site.data.tracker_url)) ? 'yes' : 'manual')
  }

  const m = pagesSettingsTracking.tracker
  return (
    <section
      aria-labelledby="tracking-settings-heading"
      className="flex flex-col gap-4 rounded-lg bg-card p-4 md:p-5 text-card-foreground"
    >
      <header className="flex flex-col gap-1">
        <h2 id="tracking-settings-heading" className="text-lg font-semibold">
          {m.heading}
        </h2>
        <p className="text-sm text-muted-foreground">
          {m.description}
        </p>
      </header>
      {settings && savedSettings ? (
        <form className="flex flex-col gap-5" onSubmit={submit}>
          <FieldSet>
            <FieldLegend variant="label">{m.featuresLegend}</FieldLegend>
            <FieldGroup className="gap-4">
              {controls.map((control) => (
                <Field key={control.key} orientation="horizontal">
                  <FieldContent>
                    <FieldLabel htmlFor={`tracker-${control.key}`}>{m.controls[control.key].label}</FieldLabel>
                    <FieldDescription>{m.controls[control.key].help}</FieldDescription>
                  </FieldContent>
                  <Switch
                    id={`tracker-${control.key}`}
                    checked={settings[control.key]}
                    disabled={save.isPending}
                    onCheckedChange={(checked) =>
                      setSettings((current) =>
                        current ? { ...current, [control.key]: checked } : current,
                      )
                    }
                  />
                </Field>
              ))}
            </FieldGroup>
          </FieldSet>
          <FieldSet>
            <FieldLegend variant="label">{m.protectionLegend}</FieldLegend>
            <FieldGroup className="gap-4">
              <Field orientation="horizontal">
                <FieldContent>
                  <FieldLabel htmlFor="strict-origin">{m.strictOrigin}</FieldLabel>
                  <FieldDescription>
                    {m.strictOriginHelp}
                  </FieldDescription>
                </FieldContent>
                <Switch
                  id="strict-origin"
                  checked={strictOrigin}
                  disabled={save.isPending}
                  onCheckedChange={setStrictOrigin}
                />
              </Field>
              <Field>
                <FieldLabel htmlFor="blocked-referrers">{m.blockedReferrers}</FieldLabel>
                <Textarea
                  id="blocked-referrers"
                  value={blockedReferrers}
                  disabled={save.isPending}
                  placeholder="spam.example"
                  onChange={(event) => setBlockedReferrers(event.target.value)}
                />
                <FieldDescription>{m.blockedReferrersHelp}</FieldDescription>
              </Field>
            </FieldGroup>
          </FieldSet>
          <Alert>
            <AlertTitle>{m.notAuthenticationTitle}</AlertTitle>
            <AlertDescription>
              {m.notAuthenticationBody}
            </AlertDescription>
          </Alert>
          <Field>
            <FieldTitle>{m.scriptUrl}</FieldTitle>
            <div className="flex flex-col items-start gap-3 sm:flex-row sm:items-center">
              <code className="max-w-full overflow-x-auto rounded-lg bg-muted px-3 py-2 text-xs select-all">
                {site.data?.tracker_url}
              </code>
              <Button type="button" variant="outline" onClick={() => void copyURL()}>
                {copied === 'yes' ? (
                  <CheckIcon data-icon="inline-start" />
                ) : (
                  <CopyIcon data-icon="inline-start" />
                )}
                {m.copyScriptUrl}
              </Button>
            </div>
            {copied ? (
              <FieldDescription role="status">
                {copied === 'yes' ? uiFlows.common.copied : m.copyManual}
              </FieldDescription>
            ) : null}
          </Field>
          <FieldDescription>
            {m.coreNote}
          </FieldDescription>
          <FieldDescription>{m.cacheNote}</FieldDescription>
          <FieldError>{save.error instanceof Error ? save.error.message : null}</FieldError>
          <Button className="self-start" type="submit" disabled={!dirty || save.isPending}>
            {save.isPending ? uiFlows.common.saving : m.save}
          </Button>
        </form>
      ) : site.isError ? (
        <FieldError>
          {site.error instanceof Error
            ? site.error.message
            : m.loadFailed}
        </FieldError>
      ) : (
        <p className="text-sm text-muted-foreground">{m.loading}</p>
      )}
    </section>
  )
}
