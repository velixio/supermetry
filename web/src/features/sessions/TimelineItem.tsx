import { Badge } from '@/components/ui/badge'

import type { SessionTimelineItem } from './types'
import { fmt } from '@/lib/format'
import { pagesSiteProfiles } from '@/messages/pagesSiteProfiles'

export function TimelineItem({ item, timeZone, onClick }: { item: SessionTimelineItem; timeZone: string; onClick?: () => void }) {
  const props = item.props ? Object.entries(item.props) : []
  const content = (
    <>
      <div className="flex flex-wrap items-center gap-2">
        <Badge variant={item.kind === 'pageview' ? 'secondary' : 'outline'}>{(pagesSiteProfiles.events.kinds as Record<string, string>)[item.kind] ?? item.kind}</Badge>
        <span className="font-medium">{item.name}</span>
        <time className="text-xs text-muted-foreground" dateTime={item.ts}>{fmt.dateTime(item.ts, timeZone)}</time>
      </div>
      <span className="text-sm text-muted-foreground">{item.page}</span>
      {props.map(([key, value]) => (
        <span className="text-xs text-muted-foreground" key={key}>{key}: {String(value)}</span>
      ))}
    </>
  )
  return (
    <li className="flex flex-col gap-1 border-s-2 border-border py-1 ps-4">
      {onClick ? (
        <button className="flex flex-col gap-1 rounded-md text-start outline-none focus-visible:ring-2 focus-visible:ring-ring" type="button" onClick={onClick}>
          {content}
        </button>
      ) : content}
    </li>
  )
}
