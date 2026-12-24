import { pagesSettingsTracking } from '@/messages/pagesSettingsTracking'
import type { TrackingPolicy } from '@/features/sites/types'
import type { Role } from '@/components/Sidebar'
import { InfoTip } from '@/components/InfoTip'
import { Field, FieldContent, FieldDescription, FieldLabel } from '@/components/ui/field'
import { Switch } from '@/components/ui/switch'

export function ProfilesSettings({
  enabled,
  onChange,
  role,
  policy,
}: {
  enabled: boolean
  onChange: (enabled: boolean) => void
  role: Role
  policy?: TrackingPolicy
}) {
  const canManage = role === 'owner' || role === 'admin'
  const canChange = canManage && policy?.instance_mode === 'identified'
  const m = pagesSettingsTracking.profiles
  const modeName = (mode: string) => (m.modes as Record<string, string>)[mode] ?? mode
  return (
    <Field data-disabled={!canChange} orientation="horizontal" className="rounded-md bg-muted/50 p-3">
      <FieldContent>
        <div className="flex items-center gap-1.5">
          <FieldLabel htmlFor="profiles-enabled">{m.enable}</FieldLabel>
          <InfoTip label={m.about}>
            <span className="flex flex-col gap-1.5">
              <span>{m.tipCollectionMode}</span>
              <span>{m.tipEnabling}</span>
              {policy?.instance_mode === 'anonymous' ? <span>{m.tipAnonymous}</span> : null}
            </span>
          </InfoTip>
        </div>
        <FieldDescription>{m.consentWarning}</FieldDescription>
        {policy ? (
          <FieldDescription>
            {(policy.configured_profiles_enabled ? m.policyOptInOn : m.policyOptInOff)(modeName(policy.effective_mode), modeName(policy.instance_mode))}
            {policy.instance_mode === 'anonymous' ? ` ${m.adminMustSelect}` : ''}
          </FieldDescription>
        ) : <FieldDescription>{m.policyUnavailable}</FieldDescription>}
        {!canManage ? <FieldDescription>{m.unauthorized}</FieldDescription> : null}
      </FieldContent>
      <Switch
        aria-label={m.enable}
        checked={enabled}
        disabled={!canChange}
        id="profiles-enabled"
        onCheckedChange={onChange}
      />
    </Field>
  )
}
