import { Badge } from '@/components/ui/badge'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
import { Switch } from '@/components/ui/switch'
import { ErrorState } from '@/components/ErrorState'
import { ErrorLine } from '@/features/admin/AdminCommon'
import { fmt } from '@/lib/format'
import { useSetTrendingEnabled, useTrending, type TrendingSighting, type TrendingStatus } from './trendingApi'
import { OtherZone } from '@/components/TimesIn'
import { useStarsOrg } from './starsOrg'
import { trendingText as t } from './trendingMessages'

function listName(s: TrendingSighting, language: string) {
  if (!s.list_language) return t.allLanguages
  // Show the repository's own spelling of its language when this is its list.
  return language.toLowerCase() === s.list_language ? language : s.list_language
}

function windowName(s: TrendingSighting) {
  return s.since === 'daily' ? t.daily : t.weekly
}

function Episode({ s, language, timeZone }: { s: TrendingSighting; language: string; timeZone: string }) {
  const from = fmt.dateTime(s.first_seen_at, timeZone)
  const name = listName(s, language)
  return (
    <li className="flex flex-wrap items-center gap-x-3 gap-y-1 px-3 py-2 text-sm">
      <Badge variant="secondary" className="tabular-nums" aria-label={t.rankLabel(name, windowName(s), s.last_rank)}>
        {t.rank(s.last_rank)}
      </Badge>
      <span className="min-w-0 font-medium">{name} · {windowName(s)}</span>
      <span className="text-muted-foreground">{t.best(s.best_rank)}</span>
      <span className="text-muted-foreground">{s.left_at ? t.span(from, fmt.dateTime(s.left_at, timeZone)) : t.from(from)}</span>
    </li>
  )
}

function statusLine(data: TrendingStatus, timeZone: string) {
  switch (data.status) {
    case 'off': return t.off
    case 'waiting': return t.waiting
    case 'unreadable': return t.unreadable
    default: return data.last_checked_at ? t.watching(fmt.dateTime(data.last_checked_at, timeZone)) : t.watchingNever
  }
}

/** The repository page's trending card: opt-in switch, watcher status, current appearances and history. */
export function StarsTrending({ repoId, timeZone }: { repoId: number; timeZone: string }) {
  const { canManage } = useStarsOrg()
  const trending = useTrending(repoId)
  const setEnabled = useSetTrendingEnabled(repoId)
  const data = trending.data
  const history = data?.episodes.filter((e) => e.left_at) ?? []
  return (
    <Card className="min-w-0" aria-labelledby="stars-trending">
      <CardHeader>
        <CardTitle id="stars-trending" className="text-base font-semibold">{t.title}</CardTitle>
        <p className="text-xs text-muted-foreground">{t.description}</p>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {trending.isError ? (
          <ErrorState detail={trending.error instanceof Error ? trending.error.message : undefined} onRetry={() => void trending.refetch()} />
        ) : !data ? <Skeleton aria-label={t.loading} className="h-16 w-full" /> : (
          <>
            {canManage ? (
              <label htmlFor="trending-enabled" className="flex max-sm:min-h-11 w-fit items-center gap-2 pe-2 text-sm">
                <Switch id="trending-enabled" checked={data.enabled} disabled={setEnabled.isPending}
                  onCheckedChange={(enabled) => setEnabled.mutate(enabled)} />
                {t.enable}
              </label>
            ) : null}
            <p role="status" className={data.status === 'unreadable' ? 'text-sm text-destructive' : 'text-sm'}>{statusLine(data, timeZone)}</p>
            {data.last_checked_at || data.episodes.length > 0 ? <OtherZone timeZone={timeZone} /> : null}
            {data.deferred_lists > 0 && data.enabled ? <p className="text-xs text-muted-foreground">{t.deferred(data.deferred_lists)}</p> : null}
            <ErrorLine error={setEnabled.error} />
            {data.enabled || data.episodes.length > 0 ? (
              <>
                <section aria-labelledby="trending-now" className="flex flex-col gap-1">
                  <h3 id="trending-now" className="text-sm font-medium">{t.current}</h3>
                  {data.current.length === 0 ? <p className="text-sm text-muted-foreground">{t.nowEmpty}</p> : (
                    <ul className="flex flex-col">
                      {data.current.map((s) => <Episode key={s.id} s={s} language={data.language} timeZone={timeZone} />)}
                    </ul>
                  )}
                </section>
                <section aria-labelledby="trending-history" className="flex flex-col gap-1">
                  <h3 id="trending-history" className="text-sm font-medium">{t.history}</h3>
                  {history.length === 0 ? <p className="text-sm text-muted-foreground">{t.historyEmpty}</p> : (
                    <ul className="flex flex-col">
                      {history.map((s) => <Episode key={s.id} s={s} language={data.language} timeZone={timeZone} />)}
                    </ul>
                  )}
                </section>
              </>
            ) : null}
            <p className="text-xs text-muted-foreground">{t.caveat}</p>
          </>
        )}
      </CardContent>
    </Card>
  )
}
