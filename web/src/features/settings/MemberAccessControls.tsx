import { interpolate } from '@/lib/i18n'
import { pagesSettingsMembers } from '@/messages/pagesSettingsMembers'
import { useId } from 'react'
import { MemberRoleSelect, type MemberRole } from './MemberRoleSelect'

export const projectGrants = ['profiles.read', 'replay.read', 'data.export'] as const
/** Their labels and descriptions in pagesSettingsMembers.access.grants, read when rendering. A message key cannot contain a dot. */
const grantMessages = { 'profiles.read': 'profilesRead', 'replay.read': 'replayRead', 'data.export': 'dataExport' } as const

/** The name of a permission; one that this version does not know keeps its own. */
export function grantLabel(grant: string): string {
  return grant in grantMessages ? pagesSettingsMembers.access.grants[grantMessages[grant as keyof typeof grantMessages]].label : grant
}

export type MemberAccess = {
  role: MemberRole
  site_ids: number[] | null
  capabilities: string[]
}

export function siteAccessLabel(siteIds?: number[] | null): string {
  return siteIds == null
    ? pagesSettingsMembers.access.allProjects
    : siteIds.length === 0
      ? pagesSettingsMembers.access.noProjects
      : interpolate(pagesSettingsMembers.access.selectedCount, { count: siteIds.length })
}

export function MemberAccessControls({
  value,
  actorRole,
  sites,
  disabled = false,
  allowOwner = true,
  onChange,
}: {
  value: MemberAccess
  actorRole: MemberRole
  sites: { id: number; name: string }[]
  disabled?: boolean
  allowOwner?: boolean
  onChange: (changes: Partial<MemberAccess>) => void
}) {
  const id = useId()
  const m = pagesSettingsMembers.access
  const preset = value.role === 'owner' || value.role === 'admin'
  const scope =
    value.site_ids === null
      ? 'all'
      : value.site_ids.length === 0
        ? 'none'
        : 'selected'
  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-end gap-4">
        <label className="flex flex-col gap-1 text-sm">
          {m.role}
          <MemberRoleSelect
            allowOwner={allowOwner}
            actorRole={actorRole}
            value={value.role}
            disabled={disabled}
            onChange={(role) => onChange({ role })}
          />
        </label>
        <label className="flex max-w-full min-w-0 flex-col gap-1 text-sm" htmlFor={`${id}-sites`}>
          {m.projectAccess}
          <select
            id={`${id}-sites`}
            className="h-9 max-w-full rounded-lg border bg-background px-3 text-sm disabled:opacity-50"
            value={preset ? 'all' : scope}
            disabled={disabled || preset}
            onChange={(event) =>
              onChange({
                site_ids:
                  event.target.value === 'all'
                    ? null
                    : event.target.value === 'none'
                      ? []
                      : sites.map((site) => site.id),
              })
            }
          >
            <option value="all">{m.allProjects}</option>
            <option value="selected" disabled={sites.length === 0}>
              {m.selectedProjects}
            </option>
            <option value="none">{m.noProjects}</option>
          </select>
        </label>
      </div>
      {!preset && scope === 'selected' ? (
        <fieldset className="flex flex-wrap gap-3">
          <legend className="mb-2 text-xs text-muted-foreground">
            {m.selectedProjects}
          </legend>
          {sites.map((site) => (
            <label className="flex items-center gap-2 text-sm" key={site.id}>
              <input
                type="checkbox"
                disabled={disabled}
                checked={value.site_ids?.includes(site.id) === true}
                onChange={(event) =>
                  onChange({
                    site_ids: event.target.checked
                      ? [...(value.site_ids ?? []), site.id]
                      : (value.site_ids ?? []).filter((id) => id !== site.id),
                  })
                }
              />
              {site.name}
            </label>
          ))}
        </fieldset>
      ) : null}
      {!preset && scope === 'none' ? (
        <p className="text-sm text-muted-foreground">
          {m.noProjectAccess}
        </p>
      ) : null}
      <fieldset className="flex flex-col gap-2">
        <legend className="mb-2 text-sm font-medium">
          {m.sensitivePermissions}
        </legend>
        {projectGrants.map((grant) => (
          <label key={grant} className="flex items-start gap-2 text-sm">
            <input
              className="mt-1"
              type="checkbox"
              checked={preset || value.capabilities.includes(grant)}
              disabled={disabled || preset}
              onChange={(event) =>
                onChange({
                  capabilities: event.target.checked
                    ? [...value.capabilities, grant]
                    : value.capabilities.filter((item) => item !== grant),
                })
              }
            />
            <span>
              {m.grants[grantMessages[grant]].label}
              <span className="block text-xs text-muted-foreground">
                {m.grants[grantMessages[grant]].description}
              </span>
            </span>
          </label>
        ))}
        {preset ? (
          <p className="text-xs text-muted-foreground">
            {value.role === 'owner' ? m.includedInOwner : m.includedInAdmin}
          </p>
        ) : null}
      </fieldset>
    </div>
  )
}
