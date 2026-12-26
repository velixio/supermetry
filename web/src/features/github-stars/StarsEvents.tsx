import { useState, type FormEvent } from 'react'

import {
  AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent,
  AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from '@/components/ui/empty'
import { Input } from '@/components/ui/input'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { fmt } from '@/lib/format'
import { useLoadMore } from '@/lib/useLoadMore'
import { mainGithubStars } from '@/messages/mainGithubStars'
import { ErrorLine, rowFocusClass } from '@/features/admin/AdminCommon'
import { useEraseStarsUser, useStarsEvents } from './githubStarsApi'
import { OtherZone } from '@/components/TimesIn'
import { useStarsOrg } from './starsOrg'

const loginPattern = /^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$/

export function StarsEvents({ repoId, timeZone }: { repoId: number; timeZone: string }) {
  const { canManage } = useStarsOrg()
  const events = useStarsEvents(repoId)
  const erase = useEraseStarsUser(repoId)
  const [login, setLogin] = useState('')
  const [target, setTarget] = useState<string | null>(null)
  const [done, setDone] = useState<number | null>(null)
  const rows = events.data?.pages.flatMap((page) => page.data) ?? []
  const { list, loadMore, loadMoreError, listError } = useLoadMore<HTMLTableSectionElement>(events, rows.length, String(repoId))
  const validLogin = loginPattern.test(login.trim())
  const ask = (value: string) => { erase.reset(); setDone(null); setTarget(value) }
  const submit = (event: FormEvent) => {
    event.preventDefault()
    if (validLogin) ask(login.trim())
  }
  const confirm = () => {
    if (!target) return
    erase.mutate(target, { onSuccess: (result) => { setDone(result.deleted_events); setTarget(null); setLogin('') } })
  }
  return (
    <section aria-labelledby="stars-events" className="flex min-w-0 flex-col gap-3">
      <h2 id="stars-events" className="text-base font-semibold">{mainGithubStars.events}</h2>
      {rows.length > 0 ? <OtherZone timeZone={timeZone} /> : null}
      <ErrorLine error={listError} />
      {events.isSuccess && rows.length === 0 ? (
        <Empty><EmptyHeader><EmptyTitle>{mainGithubStars.eventsEmpty}</EmptyTitle><EmptyDescription>{mainGithubStars.eventsEmptyHint}</EmptyDescription></EmptyHeader></Empty>
      ) : rows.length > 0 ? (
        <div className="overflow-x-auto rounded-lg">
          <Table className="min-w-[36rem]">
            <TableHeader>
              <TableRow>
                <TableHead>{mainGithubStars.user}</TableHead><TableHead>{mainGithubStars.action}</TableHead>
                <TableHead>{mainGithubStars.when}</TableHead><TableHead>{mainGithubStars.source}</TableHead>
                {canManage ? <TableHead><span className="sr-only">{mainGithubStars.erase}</span></TableHead> : null}
              </TableRow>
            </TableHeader>
            <TableBody ref={list}>
              {rows.map((row) => (
                <TableRow key={row.id} tabIndex={-1} className={rowFocusClass}>
                  <TableCell className="font-medium">{row.login}</TableCell>
                  <TableCell><Badge variant={row.action === 'starred' ? 'secondary' : 'outline'}>{row.action === 'starred' ? mainGithubStars.starred : mainGithubStars.unstarred}</Badge></TableCell>
                  <TableCell>{fmt.dateTime(row.occurred_at, timeZone)}</TableCell>
                  <TableCell>{row.source}</TableCell>
                  {canManage ? <TableCell className="text-end">
                    <Button type="button" variant="ghost" size="sm" className="max-sm:min-h-11" aria-label={mainGithubStars.eraseRow(row.login)} onClick={() => ask(row.login)}>{mainGithubStars.erase}</Button>
                  </TableCell> : null}
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      ) : null}
      {events.hasNextPage ? (
        <div className="flex flex-col gap-2">
          <ErrorLine error={loadMoreError} />
          <Button type="button" variant="outline" className="max-sm:min-h-11 self-start" aria-disabled={events.isFetchingNextPage} onClick={() => void loadMore()}>
            {events.isFetchingNextPage ? mainGithubStars.loadingMore : mainGithubStars.loadMore}
          </Button>
        </div>
      ) : null}

      {canManage ? <form className="flex flex-col gap-2 rounded-md bg-muted/40 p-3" onSubmit={submit}>
        <h3 className="text-sm font-semibold">{mainGithubStars.erase}</h3>
        <p className="text-sm text-muted-foreground">{mainGithubStars.eraseDescription}</p>
        <div className="flex flex-wrap items-end gap-2">
          <label className="flex min-w-0 flex-1 basis-48 flex-col gap-1 text-sm font-medium">
            {mainGithubStars.eraseLogin}
            <Input className="max-sm:min-h-11" value={login} maxLength={39} autoComplete="off" onChange={(event) => setLogin(event.target.value)} />
          </label>
          <Button type="submit" variant="destructive" className="max-sm:min-h-11" disabled={!validLogin}>{mainGithubStars.erase}</Button>
        </div>
        {done !== null ? <p role="status" className="text-sm">{mainGithubStars.erased(done)}</p> : null}
      </form> : null}

      <AlertDialog open={target !== null} onOpenChange={(open) => { if (!open && !erase.isPending) setTarget(null) }}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{mainGithubStars.eraseTitle(target ?? '')}</AlertDialogTitle>
            <AlertDialogDescription>{mainGithubStars.eraseBody}</AlertDialogDescription>
          </AlertDialogHeader>
          <ErrorLine error={erase.error} />
          <AlertDialogFooter>
            <AlertDialogCancel disabled={erase.isPending}>{mainGithubStars.cancel}</AlertDialogCancel>
            <AlertDialogAction variant="destructive" disabled={erase.isPending} onClick={(event) => { event.preventDefault(); confirm() }}>
              {erase.isPending ? mainGithubStars.erasing : mainGithubStars.eraseConfirm}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </section>
  )
}
