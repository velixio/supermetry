/** The names that the reader of an audit log already has, by their number. */
export type KnownNames = Partial<Record<'site' | 'user' | 'organization', (id: number) => string | undefined>>

type EntryWithTarget = {
  target_type: string
  target_id: number | string
  metadata?: Record<string, unknown> | null
}

// Which field of the metadata names the target. The metadata can hold more, for example the
// email address of an invitation; that is not shown.
const nameField: Record<string, string> = {
  api_key: 'name', export_schedule: 'bucket', github_star_repo: 'repo', instance: 'place', integration_connection: 'provider',
  link: 'slug', org: 'name', organization: 'slug', site: 'name', stripe_connection: 'provider', tracking_pixel: 'tag',
}
const kinds: Record<string, keyof KnownNames> = { membership: 'user', org: 'organization' }

const text = (value: unknown) => (typeof value === 'string' && value ? value : undefined)

/** What an entry of an audit log is about, or undefined if nothing in it or in the known names tells it. */
export function targetName(entry: EntryWithTarget, known: KnownNames): string | undefined {
  const { target_type: type, metadata } = entry
  const { from_version: from, target_version: to } = metadata ?? {}
  if (type === 'update_job') return text(from) && text(to) ? `${from} → ${to}` : text(to)
  return known[kinds[type] ?? type as keyof KnownNames]?.(Number(entry.target_id)) ?? text(metadata?.[nameField[type] ?? ''])
}

/** The project of an entry about something inside it. */
export function targetSite(entry: EntryWithTarget, known: KnownNames): string | undefined {
  const site = entry.metadata?.site_id
  return entry.target_type !== 'site' && typeof site === 'number' ? known.site?.(site) : undefined
}

/** The target of an entry: its name if there is one, its kind and number, and the project that it is in. */
export function AuditTarget({ entry, known }: { entry: EntryWithTarget; known: KnownNames }) {
  const name = targetName(entry, known)
  const site = targetSite(entry, known)
  const number = `${entry.target_type} ${entry.target_id}`
  return (
    <div className="wrap-anywhere">
      <p>{name ? <bdi>{name}</bdi> : number}</p>
      {name || site ? (
        <p className="text-xs text-muted-foreground">
          {name ? number : null}{name && site ? ' · ' : null}{site ? <bdi>{site}</bdi> : null}
        </p>
      ) : null}
    </div>
  )
}
