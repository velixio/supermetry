import type { ReactNode } from 'react'

import { pagesSettingsSite } from '@/messages/pagesSettingsSite'

export type ActorOfEntry = {
  actor_user_id?: number
  actor?: { kind: string; name?: string; email?: string; prefix?: string }
  metadata?: { impersonated_by?: unknown; method?: unknown } | null
}

/** Who caused an entry of an audit log. */
export function AuditActor({ entry }: { entry: ActorOfEntry }) {
  const t = pagesSettingsSite.audit.actor
  const id = String(entry.actor_user_id ?? '')
  const { kind, name, email, prefix } = entry.actor ?? {}
  // On the command line nobody signs in, so the server only knows that it was used there.
  let first: ReactNode = kind !== 'system' ? '–' : entry.metadata?.method === 'command_line' ? t.commandLine : t.system
  let second: ReactNode = null
  if (kind === 'user') [first, second] = [<bdi>{name || email}</bdi>, name ? <bdi>{email}</bdi> : null]
  else if (kind === 'api_key') [first, second] = [<bdi>{name}</bdi>, <>{t.apiKey} <code>{prefix}</code></>]
  else if (kind === 'not_member') first = t.notMember(id)
  else if (kind === 'deleted_user') first = t.deleted(id)
  else if (kind === 'admin_api_key') first = t.adminApiKey
  else if (kind === 'unknown') first = t.unknown
  else if (kind === 'system_or_deleted_api_key') first = t.systemOrDeletedKey
  return (
    <div className="sm:min-w-40 wrap-anywhere">
      <p>{first}</p>
      {second ? <p className="text-xs text-muted-foreground">{second}</p> : null}
      {entry.metadata?.impersonated_by ? <p className="text-xs text-muted-foreground">{t.signedInAs}</p> : null}
    </div>
  )
}
