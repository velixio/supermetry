import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'
import { useEffect, useState } from 'react'

import { LoaderCircleIcon } from 'lucide-react'

import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { cn } from '@/lib/utils'
import { deleteSite, getSite } from '@/features/sites/api'
import { isReauthRequired } from '@/lib/reauth'
import { useReauth } from '@/lib/useReauth'
import { pagesSiteSites } from '@/messages/pagesSiteSites'
import { heartbeatDemo } from './api'

type DemoSiteSummary = {
  id: number
  name: string
  public_id?: string
  is_demo?: boolean
  demo_ready?: boolean
  demo_failed?: boolean
  demo_expires_at?: string
}

export function demoSiteRefetchInterval(query: {
  state: { data?: { demo_ready?: boolean; demo_failed?: boolean } }
}): 2000 | false {
  return query.state.data?.demo_ready === false && query.state.data.demo_failed !== true ? 2_000 : false
}

export function DemoBanner({
  org,
  site,
}: {
  org: { id: number; slug: string }
  site: DemoSiteSummary
}) {
  const t = pagesSiteSites.demo.banner
  useDemoHeartbeat(site.id)
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const current = useQuery({
    queryKey: ['site', site.id],
    queryFn: () => getSite(site.id, org.id),
    initialData: site,
    refetchInterval: demoSiteRefetchInterval,
    retry: (count, error) => !isNotFound(error) && count < 1,
  })
  useEffect(() => {
    if (!site.demo_expires_at) return
    const expiresAt = new Date(site.demo_expires_at).getTime()
    if (!Number.isFinite(expiresAt)) return
    let interval: ReturnType<typeof setInterval> | undefined
    const refetch = () => {
      void queryClient.invalidateQueries({ queryKey: ['site', site.id], exact: true })
    }
    const start = () => {
      refetch()
      interval = setInterval(refetch, 60_000)
    }
    const timeout = setTimeout(start, Math.max(0, expiresAt - Date.now()))
    return () => {
      clearTimeout(timeout)
      if (interval !== undefined) clearInterval(interval)
    }
  }, [queryClient, site.demo_expires_at, site.id])
  useEffect(() => {
    if (!isNotFound(current.error)) return
    void queryClient.invalidateQueries({ queryKey: ['me'] })
    queryClient.removeQueries({ queryKey: ['site', site.id] })
    void navigate({ to: '/app/$org', params: { org: org.slug } })
  }, [current.error, navigate, org.slug, queryClient, site.id])
  const { withReauth, reauthDialog } = useReauth()
  const remove = useMutation({
    mutationFn: () => withReauth(() => deleteSite(site.id, org.id)),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ['me'] })
      queryClient.removeQueries({ queryKey: ['site', site.id] })
    },
  })
  const currentSite = current.data as DemoSiteSummary
  const failed = currentSite.demo_failed === true
  const ready = currentSite.demo_ready !== false
  const title = failed ? t.failedTitle : ready ? t.readyTitle : t.generatingTitle
  const description = failed
    ? t.failedDescription
    : ready
      ? t.readyDescription
      : t.generatingDescription
  const expiryShort = useDemoExpiry(currentSite.demo_expires_at)
  const expiry = expiryShort ? t.expiresIn(expiryShort) : undefined

  const [open, setOpen] = useState(false)
  const [confirming, setConfirming] = useState(false)
  // A compact chip in the app header: the page keeps its full height for data. The chip names the state
  // (and the remaining lifetime); the explanation and the remove action are one click away.
  const chipLabel = failed ? t.chipFailed : ready ? (expiryShort ? t.chipReadyWithExpiry(expiryShort) : t.chipReady) : t.chipGenerating
  // The plain ready chip adds nothing to the title, so the accessible name leaves it out.
  const plainChip = !failed && ready && !expiryShort

  return (
    <>
      <Popover open={open} onOpenChange={setOpen}>
        <PopoverTrigger asChild>
          <Button
            type="button"
            size="sm"
            variant="ghost"
            aria-label={plainChip ? title : t.chipLabel(title, chipLabel)}
            className={cn(
              'gap-1.5 rounded-md px-2 text-sm font-normal',
              failed ? 'text-destructive hover:text-destructive' : 'text-muted-foreground hover:text-foreground',
            )}
            data-testid="demo-chip"
          >
            {ready || failed
              ? <span aria-hidden="true" className={cn('size-1.5 rounded-full', failed ? 'bg-destructive' : 'bg-chart-1')} />
              : <LoaderCircleIcon aria-hidden="true" className="size-3 animate-spin motion-reduce:animate-none" />}
            <span aria-hidden="true" className="tabular-nums">{chipLabel}</span>
          </Button>
        </PopoverTrigger>
        <PopoverContent align="end" className="w-72 space-y-2 p-3 text-sm">
          <p className="font-medium">{title}</p>
          <p className="text-muted-foreground">{description}</p>
          {expiry ? <p className="text-xs text-muted-foreground tabular-nums">{expiry}</p> : null}
          <div className="flex justify-end pt-1">
            <Button type="button" size="sm" variant="ghost" className="h-7 px-2 text-muted-foreground" onClick={() => { setOpen(false); setConfirming(true) }}>
              {t.removeProject}
            </Button>
          </div>
          {remove.isError && !isReauthRequired(remove.error) ? <p role="alert" className="text-destructive">{t.removeFailed}</p> : null}
        </PopoverContent>
      </Popover>
      {reauthDialog}
      <Dialog open={confirming} onOpenChange={setConfirming}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>{t.confirmTitle}</DialogTitle>
            <DialogDescription>{t.confirmDescription}</DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <DialogClose asChild><Button type="button" variant="outline">{t.cancel}</Button></DialogClose>
            <Button type="button" variant="destructive" disabled={remove.isPending} onClick={() => remove.mutate()}>
              {remove.isPending ? t.removing : t.removeDemo}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      {remove.isError && !isReauthRequired(remove.error) && !open ? <span role="alert" className="sr-only">{t.removeFailed}</span> : null}
    </>
  )
}

function isNotFound(error: unknown): boolean {
  return typeof error === 'object' && error !== null && 'status' in error && error.status === 404
}

/** The remaining lifetime of the demo, worded as a short duration such as "45m" or "2h 5m". */
function useDemoExpiry(expiresAt?: string): string | undefined {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    if (!expiresAt) return
    const timer = setInterval(() => setNow(Date.now()), 60_000)
    return () => clearInterval(timer)
  }, [expiresAt])
  if (!expiresAt) return undefined
  const remainingMinutes = Math.max(0, Math.ceil((new Date(expiresAt).getTime() - now) / 60_000))
  if (remainingMinutes < 60) return pagesSiteSites.demo.banner.remainingMinutes(remainingMinutes)
  return pagesSiteSites.demo.banner.remainingHours(Math.floor(remainingMinutes / 60), remainingMinutes % 60)
}

function useDemoHeartbeat(siteId: number) {
  useEffect(() => {
    let timer: ReturnType<typeof setInterval> | undefined
    let stopped = false
    const stop = () => {
      if (timer !== undefined) clearInterval(timer)
      timer = undefined
    }
    const send = () => {
      void heartbeatDemo(siteId).catch((error: unknown) => {
        if (isNotFound(error)) {
          stopped = true
          stop()
        }
      })
    }
    const sync = () => {
      stop()
      if (stopped || document.visibilityState !== 'visible') return
      send()
      timer = setInterval(send, 30_000)
    }

    sync()
    document.addEventListener('visibilitychange', sync)
    return () => {
      stop()
      document.removeEventListener('visibilitychange', sync)
    }
  }, [siteId])
}
