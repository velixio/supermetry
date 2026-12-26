import { useState, type FormEvent } from 'react'

import { AuditActor } from '@/components/AuditActor'
import { targetName, type KnownNames } from '@/components/AuditTarget'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { LocalTimeInput } from '@/components/LocalTimeInput'
import { browserZone, readLocalTime } from '@/lib/localTime'
import { useLoadMore } from '@/lib/useLoadMore'
import { mainAdmin } from '@/messages/mainAdmin'
import { pagesAdmin } from '@/messages/pagesAdmin'
import { useAdminAudit, type AdminAuditEntry, type AuditFilters } from './adminApi'
import { AdminPage, ErrorLine, LoadMore, formatDate } from './AdminCommon'

const fields = [
  ['actor', 'number'],
  ['action', 'text'],
  ['org', 'number'],
] as const
const times = ['from', 'to'] as const
/** Keeps a name or a date in one piece in a line that has another direction. */
const isolated = (text: string) => `\u2068${text}\u2069`

/** The number of the target, and its name if the entries tell it. */
function target(entry: AdminAuditEntry, known: KnownNames) {
  const name = targetName(entry, known)
  return name ? `${entry.target_id} (${isolated(name)})` : entry.target_id
}

const noTimes = { from: '', to: '' }

export function AdminAuditPage() {
  const [filters, setFilters] = useState<AuditFilters>({})
  const [chosen, setChosen] = useState(noTimes)
  const audit = useAdminAudit(filters)
  const { list, loadMore, loadMoreError, listError } = useLoadMore<HTMLUListElement>(audit, audit.data?.data.length ?? 0, JSON.stringify(filters))
  const known: KnownNames = {
    user: (id) => {
      const actor = audit.data?.data.find((entry) => entry.actor_user_id === id && entry.actor?.kind === 'user')?.actor
      return actor?.name || actor?.email
    },
  }
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    const data = new FormData(event.currentTarget)
    const next: AuditFilters = {}
    for (const [name] of fields) {
      const value = String(data.get(name) ?? '').trim()
      if (value) next[name] = value
    }
    for (const name of times) {
      const time = readLocalTime(chosen[name], browserZone())
      if ('error' in time) return
      if (time.iso) next[name] = time.iso
    }
    setFilters(next)
  }
  return (
    <AdminPage title={mainAdmin.auditTitle}>
      <form className="flex flex-wrap items-end gap-3" onSubmit={submit} aria-label={pagesAdmin.audit.filtersLabel}>
        {fields.map(([name, type]) => (
          <label key={name} className="flex flex-col gap-1 text-sm font-medium">
            {pagesAdmin.audit.fields[name]}
            <Input name={name} type={type} min={type === 'number' ? 1 : undefined} maxLength={200} className="w-44" />
          </label>
        ))}
        {times.map((name) => (
          <div key={name} className="flex w-44 flex-col gap-1">
            <label className="text-sm font-medium" htmlFor={`audit-${name}`}>{pagesAdmin.audit.fields[name]}</label>
            <LocalTimeInput id={`audit-${name}`} value={chosen[name]} zone={browserZone()} onChange={(value) => setChosen((old) => ({ ...old, [name]: value }))} />
          </div>
        ))}
        <Button type="submit" variant="outline" className="max-sm:min-h-11">{pagesAdmin.audit.filter}</Button>
        <Button type="reset" variant="ghost" className="max-sm:min-h-11" onClick={() => { setFilters({}); setChosen(noTimes) }}>{pagesAdmin.audit.clear}</Button>
      </form>
      <ErrorLine error={listError} />
      {audit.isPending ? <p role="status" className="text-sm text-muted-foreground">{mainAdmin.loading}</p> : null}
      {audit.data && audit.data.data.length === 0 ? <p className="text-sm text-muted-foreground">{mainAdmin.empty}</p> : null}
      <ul ref={list} className="flex flex-col rounded-lg text-sm">
        {audit.data?.data.map((entry) => (
          <li key={entry.id} tabIndex={-1} className="flex flex-wrap items-baseline justify-between gap-2 rounded-lg px-3 py-2 outline-none focus-visible:ring-[3px] focus-visible:ring-ring/50">
            <div className="min-w-0">
              <p className="font-medium wrap-anywhere">{entry.action}</p>
              <AuditActor entry={entry} />
            </div>
            {/* The number of the user is what the filter takes. The name of a deleted user already has it. */}
            <span className="min-w-0 text-muted-foreground wrap-anywhere">{entry.actor_user_id && entry.actor?.kind !== 'deleted_user'
              ? pagesAdmin.audit.entryWithActor(entry.actor_user_id, entry.target_type, target(entry, known), isolated(formatDate(entry.created_at)))
              : pagesAdmin.audit.entry(entry.target_type, target(entry, known), isolated(formatDate(entry.created_at)))}</span>
          </li>
        ))}
      </ul>
      <LoadMore query={audit} loadMore={loadMore} error={loadMoreError} />
    </AdminPage>
  )
}
