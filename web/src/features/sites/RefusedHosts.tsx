import { useEffect, useRef, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'

import { ConfirmDangerDialog } from '@/components/ConfirmDangerDialog'
import { Button } from '@/components/ui/button'
import { privateRequest } from '@/features/settings/privateApi'
import { relativeTime } from '@/features/sites/InstallStatus'
import type { ManagedSite } from '@/features/sites/types'
import { uiFlows } from '@/messages/uiFlows'

type RefusedHost = { host: string; last_seen_at: string }

/**
 * Hosts whose events the server refused lately, each with a button to allow it. Anybody can send such names, so
 * they are shown as plain text, never as a link, and allowing one asks first.
 */
export function RefusedHosts({ orgId, siteId, waiting = false }: {
  orgId: number
  siteId: number
  /** Still without a first event: look again every few seconds. */
  waiting?: boolean
}) {
  const text = uiFlows.refusedHosts
  const client = useQueryClient()
  const [allowed, setAllowed] = useState('')
  const message = useRef<HTMLParagraphElement>(null)
  const key = ['refused-hosts', siteId]
  const refused = useQuery({
    queryKey: key,
    queryFn: () => privateRequest<{ hosts: RefusedHost[] }>('GET', `/api/private/sites/${siteId}/refused-hosts`, { orgId }),
    refetchInterval: waiting ? 10_000 : false,
  })
  // The button that was pressed is gone with its row.
  useEffect(() => { if (allowed) message.current?.focus() }, [allowed])

  async function allow(host: string) {
    const path = `/api/private/sites/${siteId}`
    // The list of now, so that a domain which somebody added meanwhile stays.
    const site = await privateRequest<ManagedSite>('GET', path, { orgId })
    const hosts = site.allowed_hosts ?? []
    if (!hosts.includes(host)) {
      const saved = await privateRequest<ManagedSite>('PATCH', path, { orgId, body: { hosts: [...hosts, host] } })
      client.setQueryData(['site', siteId], saved)
    }
    client.setQueryData<{ hosts: RefusedHost[] }>(key, (old) => old && { hosts: old.hosts.filter((item) => item.host !== host) })
    void client.invalidateQueries({ queryKey: key })
    void client.invalidateQueries({ queryKey: ['tracking-status', siteId] })
    setAllowed(host)
  }

  const hosts = Array.isArray(refused.data?.hosts) ? refused.data.hosts : []
  return (
    <div className="flex flex-col gap-3 empty:sr-only" aria-live="polite">
      {allowed ? <p ref={message} tabIndex={-1} className="rounded-sm text-sm wrap-anywhere outline-none">{text.allowed(allowed)}</p> : null}
      {hosts.length > 0 ? (
        <section aria-labelledby="refused-hosts-title" className="flex flex-col gap-2 rounded-lg bg-muted/30 p-3 text-sm">
          <h3 id="refused-hosts-title" className="font-medium">{text.title}</h3>
          <p>{text.body}</p>
          <p className="font-medium">{text.warning}</p>
          <ul className="flex flex-col gap-2">
            {hosts.map(({ host, last_seen_at }) => (
              <li key={host} className="flex flex-wrap items-center justify-between gap-2">
                <span className="flex min-w-0 flex-col">
                  <code dir="ltr" className="text-start wrap-anywhere">{host}</code>
                  <span aria-live="off" className="text-xs text-muted-foreground">{text.lastSeen(relativeTime(last_seen_at, new Date()))}</span>
                </span>
                <ConfirmDangerDialog
                  trigger={<Button type="button" size="sm" variant="outline" aria-label={text.allowNamed(host)}>{text.allow}</Button>}
                  title={text.confirmTitle}
                  description={<><code dir="ltr" className="wrap-anywhere">{host}</code><br />{text.confirmBody}</>}
                  confirmLabel={text.confirm}
                  showError
                  onConfirm={() => allow(host)}
                />
              </li>
            ))}
          </ul>
        </section>
      ) : null}
    </div>
  )
}
