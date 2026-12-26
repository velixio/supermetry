import { MonitorIcon } from 'lucide-react'

import { parseSnippet } from '@/features/settings/installRecipes'
import { uiFlows } from '@/messages/uiFlows'

import { isLoopback, isPrivateHost } from './hosts'

const goingLiveURL = 'https://github.com/velixio/supermetry#going-live'

/**
 * Said beside a snippet that loads the script from localhost or from an address of the own network while the website is a
 * real domain: on the owner's own computer or in that network it can work, for every other visitor it does nothing.
 */
export function LocalServerNotice({ snippet, allowedHosts }: { snippet?: string; allowedHosts?: readonly string[] }) {
  if (!snippet || !allowedHosts || allowedHosts.some(isLoopback)) return null
  const { host } = new URL(parseSnippet(snippet, '', window.location.origin).scriptUrl)
  const network = isPrivateHost(host)
  // A website that itself is in the network, or whose address is not known, needs no public server.
  if (network ? allowedHosts.length === 0 || allowedHosts.some(isPrivateHost) : !isLoopback(host)) return null
  const t = network ? uiFlows.networkServer : uiFlows.localServer
  return (
    <aside aria-label={t.title} className="flex min-w-0 items-start gap-3 rounded-lg bg-warning/10 p-3 text-sm">
      <MonitorIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
      <div className="flex min-w-0 flex-col gap-1">
        <p className="font-medium">{t.title}</p>
        <p>{t.body(host)}</p>
        <a className="self-start font-medium underline underline-offset-4" href={goingLiveURL} target="_blank" rel="noreferrer">{uiFlows.localServer.link}</a>
      </div>
    </aside>
  )
}
