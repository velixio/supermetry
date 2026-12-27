import { useState, type FormEvent } from 'react'

import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import {
  Field,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { nativeSelectClass } from '@/lib/nativeSelect'
import { retentionOptions, retentionPolicy, type RetentionPolicy } from '@/lib/instanceConfig'
import { detailRetention } from '@/messages/detailRetention'
import { uiFlows } from '@/messages/uiFlows'

import { missingTwins, parseHosts } from './hosts'
import { TimezoneSelect } from './TimezoneSelect'
import type { RetentionDays, WebSiteInput } from './types'

export { TimezoneSelect } from './TimezoneSelect'

export function retentionLabel(days: number): string {
  return days === 0 ? uiFlows.site.forever : uiFlows.site.days(days)
}

type FieldName = 'domain' | 'timezone' | 'retention' | 'currency'

const errorFields = new Map<string, FieldName>([
  ['site_timezone_invalid', 'timezone'],
  ['site_retention_invalid', 'retention'],
  ['site_retention_limited', 'retention'],
  ['site_currency_invalid', 'currency'],
  ['site_currency_permanent', 'currency'],
  ['currency_owner_only', 'currency'],
])

/** Which field an error of the server is about, so the message appears next to it. */
export function siteErrorField(error: unknown): FieldName {
  const code = error && typeof error === 'object' && 'code' in error ? String(error.code) : ''
  return errorFields.get(code) ?? 'domain'
}

/**
 * The first host that is not a domain: no dot, and not localhost. Managed instances reject these
 * because the tracker could never match them. Mirrors the server rule; `*.` wildcards are looked through.
 */
export function firstNonDomainHost(hosts: string[]): string | undefined {
  return hosts.find((host) => {
    const name = host.trim().toLowerCase().replace(/^\*\./, '')
    return !name.includes('.') && name !== 'localhost'
  })
}

/** The site name a hostname suggests: supermetry.com for www.supermetry.com. */
export function nameFromDomain(host: string): string {
  return host.replace(/^www\./i, '')
}

/**
 * The first-site form: a domain and a time zone. Retention and the permanent revenue currency
 * sit under "Advanced options" with safe defaults, so nothing irreversible blocks the first run.
 */
export function SiteForm({
  submitLabel,
  onSubmit,
  secondaryAction,
  retention,
  requireDomain = false,
}: {
  submitLabel: string
  onSubmit: (input: WebSiteInput) => Promise<void>
  secondaryAction?: React.ReactNode
  /** The instance policy once loaded. Until then keep-forever stays hidden and the server's default applies. */
  retention?: RetentionPolicy
  /** True on managed instances, where a host must look like a domain. Self-hosted sites may use single-label names. */
  requireDomain?: boolean
}) {
  const policy = retention ?? { ...retentionPolicy(undefined), forever: false }
  // Only a retention the user picked is sent; otherwise the server applies the instance default.
  const [chosenDays, setChosenDays] = useState<RetentionDays>()
  const options = retentionOptions(policy)
  const selectedDays = chosenDays !== undefined && options.includes(chosenDays) ? chosenDays : undefined
  const days = selectedDays ?? policy.defaultDays
  const [error, setError] = useState<{ field: FieldName; message: string } | null>(null)
  const [submitting, setSubmitting] = useState(false)
  const [currency, setCurrency] = useState('')
  const [advancedOpen, setAdvancedOpen] = useState(false)
  const [domains, setDomains] = useState('')
  // Twins the person took out. A twin stays out while the domain is edited.
  const [withoutTwins, setWithoutTwins] = useState<string[]>([])
  const typedHosts = parseHosts(domains)
  const twins = missingTwins(typedHosts)

  function focusField(field: FieldName) {
    const ids: Record<FieldName, string> = { domain: 'site-domains', timezone: 'site-timezone', retention: 'site-retention', currency: 'site-revenue-currency' }
    if (field === 'retention' || field === 'currency') setAdvancedOpen(true)
    requestAnimationFrame(() => document.getElementById(ids[field])?.focus())
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (submitting) return
    setError(null)
    setSubmitting(true)
    const data = new FormData(event.currentTarget)
    const typed = parseHosts(String(data.get('domains') ?? ''))
    const hosts = [...typed, ...missingTwins(typed).filter((twin) => !withoutTwins.includes(twin))]
    const bad = requireDomain ? firstNonDomainHost(typed) : undefined
    if (bad) {
      setError({ field: 'domain', message: uiFlows.site.notDomain(bad) })
      focusField('domain')
      setSubmitting(false)
      return
    }
    try {
      await onSubmit({
        name: nameFromDomain(hosts[0] ?? ''),
        hosts,
        timezone: String(data.get('timezone') ?? 'UTC').trim(),
        ...(selectedDays !== undefined ? { retention_days: selectedDays } : {}),
        ...(currency ? { revenue_currency: currency } : {}),
      })
    } catch (cause) {
      const message = cause instanceof Error ? cause.message : uiFlows.site.createFailed
      const field = siteErrorField(cause)
      setError({ field, message })
      focusField(field)
    } finally {
      setSubmitting(false)
    }
  }

  const errorFor = (field: FieldName) => (error?.field === field ? error.message : '')
  const domainError = errorFor('domain')
  const retentionError = errorFor('retention')
  const currencyError = errorFor('currency')

  return (
    <form className="flex flex-col gap-5" onSubmit={(event) => void submit(event)}>
      <FieldGroup>
        <Field data-invalid={Boolean(domainError) || undefined}>
          <FieldLabel htmlFor="site-domains">{uiFlows.site.domain}</FieldLabel>
          <Input
            id="site-domains"
            name="domains"
            inputMode="url"
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            placeholder="example.com…"
            value={domains}
            onChange={(event) => setDomains(event.target.value)}
            aria-invalid={Boolean(domainError) || undefined}
            aria-describedby={domainError ? 'site-domains-hint site-domains-error' : 'site-domains-hint'}
            required
          />
          <FieldDescription id="site-domains-hint">{uiFlows.site.domainHint}{requireDomain ? ` ${uiFlows.site.domainHintManaged}` : ''}</FieldDescription>
          {domainError ? <FieldError id="site-domains-error">{domainError}</FieldError> : null}
        </Field>
        {twins.length > 0 ? (
          <FieldSet className="gap-2">
            <FieldLegend variant="label">{uiFlows.site.acceptedFrom}</FieldLegend>
            <ul className="flex flex-col text-sm">
              {typedHosts.map((host) => <li key={host} className="flex min-h-9 items-center ps-7 max-sm:min-h-11"><span dir="ltr" className="break-all">{host}</span></li>)}
              {twins.map((twin) => (
                <li key={twin}>
                  <label className="flex min-h-9 items-center gap-3 max-sm:min-h-11">
                    <Checkbox
                      checked={!withoutTwins.includes(twin)}
                      onCheckedChange={(checked) => setWithoutTwins((current) => checked === true ? current.filter((item) => item !== twin) : [...current, twin])}
                    />
                    <span dir="ltr" className="break-all">{twin}</span>
                  </label>
                </li>
              ))}
            </ul>
            <FieldDescription>{uiFlows.site.acceptedHint}</FieldDescription>
          </FieldSet>
        ) : null}
        <TimezoneSelect error={errorFor('timezone')} hint={uiFlows.site.timezoneHint} />
        <details
          className="group rounded-lg bg-muted/40 px-3 py-2"
          open={advancedOpen}
          onToggle={(event) => setAdvancedOpen((event.currentTarget as HTMLDetailsElement).open)}
        >
          <summary className="cursor-pointer text-sm font-medium select-none">
            {uiFlows.site.advanced}
            {!advancedOpen ? (
              <span className="block text-sm font-normal text-muted-foreground">{uiFlows.site.advancedSummary(retentionLabel(days), currency)}</span>
            ) : null}
          </summary>
          <FieldGroup className="pt-4 pb-2">
            <Field data-invalid={Boolean(retentionError) || undefined}>
              <FieldLabel htmlFor="site-retention">{uiFlows.site.retention}</FieldLabel>
              <select
                id="site-retention"
                name="retention"
                value={days}
                onChange={(event) => setChosenDays(Number(event.currentTarget.value) as RetentionDays)}
                className={nativeSelectClass}
                aria-invalid={Boolean(retentionError) || undefined}
                aria-describedby={retentionError ? 'site-retention-hint site-retention-error' : 'site-retention-hint'}
              >
                {options.map((days) => (
                  <option key={days} value={days}>{retentionLabel(days)}</option>
                ))}
              </select>
              <FieldDescription id="site-retention-hint">{days === 0 ? detailRetention.newProjectForever : detailRetention.newProject}</FieldDescription>
              {retentionError ? <FieldError id="site-retention-error">{retentionError}</FieldError> : null}
            </Field>
            <Field data-invalid={Boolean(currencyError) || undefined}>
              <FieldLabel htmlFor="site-revenue-currency">{uiFlows.site.currency}</FieldLabel>
              <Input
                id="site-revenue-currency"
                name="revenue_currency"
                onChange={(event) => setCurrency(event.currentTarget.value.trim().toUpperCase())}
                autoCapitalize="characters"
                autoComplete="off"
                spellCheck={false}
                maxLength={3}
                pattern="[A-Za-z]{3}"
                placeholder="USD…"
                className="max-w-32 uppercase"
                onInvalid={() => setAdvancedOpen(true)}
                aria-invalid={Boolean(currencyError) || undefined}
                aria-describedby={currencyError ? 'site-currency-hint site-currency-error' : 'site-currency-hint'}
              />
              <FieldDescription id="site-currency-hint">{uiFlows.site.currencyHint}</FieldDescription>
              {currencyError ? <FieldError id="site-currency-error">{currencyError}</FieldError> : null}
            </Field>
          </FieldGroup>
        </details>
      </FieldGroup>
      <div className="flex flex-wrap gap-2">
        <Button type="submit" disabled={submitting}>
          {submitting ? uiFlows.site.creating : submitLabel}
        </Button>
        {secondaryAction}
      </div>
    </form>
  )
}
