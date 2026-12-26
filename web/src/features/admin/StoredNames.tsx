import { useId, useState } from 'react'

import { Button } from '@/components/ui/button'
import { fmt } from '@/lib/format'
import { en } from '@/messages/en'
import { pagesAdmin } from '@/messages/pagesAdmin'
import type { AdminSystem } from './adminApi'

type Names = AdminSystem['stored_names'][number]

const shown = 5

function label(kind: Names['kind']): string {
  const columns = en.dashboard.columns
  switch (kind) {
    case 'path': return columns.page
    case 'referrer': return pagesAdmin.system.names.referrer
    case 'medium': return columns.utm_medium
    case 'campaign': return columns.utm_campaign
    case 'event_name': return columns.event
    default: return columns[kind]
  }
}

// A kind that is not full never shows 100%, however close it is. 0.29 * 100 is a little
// less than 29, so what is only that far from a whole number is not rounded down.
function wholePercent(fill: number): number {
  return fill >= 1 ? 100 : Math.floor(fill * 100 + 1e-9)
}

function percentText(fill: number): string {
  const percent = wholePercent(fill)
  return percent === 0 && fill > 0 ? pagesAdmin.system.names.under(fmt.percent(1)) : fmt.percent(percent)
}

function Row({ kind, fill }: Names) {
  const text = pagesAdmin.system.names
  const name = label(kind)
  const percent = percentText(fill)
  const state = fill >= 1 ? text.full : fill >= 0.8 ? text.nearlyFull : null
  return (
    <li className="flex flex-col gap-1">
      <div className="flex justify-between gap-2"><span>{name}</span><span className="tabular-nums text-muted-foreground">{percent}</span></div>
      <div role="progressbar" aria-label={name} aria-valuemin={0} aria-valuemax={100} aria-valuenow={wholePercent(fill)} aria-valuetext={percent} className="h-2 w-full overflow-hidden rounded bg-muted">
        <div className="h-full bg-primary" style={{ width: `${Math.min(1, fill) * 100}%` }} />
      </div>
      {state ? <p className="font-medium">{state}</p> : null}
    </li>
  )
}

export function StoredNames({ names }: { names: Names[] }) {
  const [open, setOpen] = useState(false)
  const id = useId()
  const text = pagesAdmin.system.names
  const sorted = [...names].sort((a, b) => b.fill - a.fill)
  const roomy = sorted.every((entry) => entry.fill < 0.01)
  const visible = open ? sorted : roomy ? [] : sorted.slice(0, shown)
  return (
    <>
      <p className="text-muted-foreground">{text.explanation}</p>
      {roomy ? <p>{text.roomy}</p> : null}
      {/* Above the list, so that it stays in place when the list grows. */}
      <Button type="button" size="sm" variant="ghost" className="-mx-3 self-start max-sm:min-h-11" aria-expanded={open} aria-controls={id} onClick={() => setOpen((value) => !value)}>
        {open ? en.setupStrip.hideAll : en.setupStrip.showAll}
      </Button>
      <ul id={id} className="flex flex-col gap-2">{visible.map((entry) => <Row key={entry.kind} {...entry} />)}</ul>
    </>
  )
}
