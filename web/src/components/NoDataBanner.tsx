import { lazy, Suspense, type ReactNode, useEffect, useState } from 'react'
import { Link } from '@tanstack/react-router'
import { useQuery, useQueryClient } from '@tanstack/react-query'

import { importKeys, importsApi } from '@/features/imports/api'
import type { FirstEventOptions } from '@/features/onboarding/FirstEventCard'
import type { ManagedSite } from '@/features/sites/types'
import { privateRequest } from '@/features/settings/privateApi'
import { en } from '@/messages/en'
import { uiFlows } from '@/messages/uiFlows'

import { WaitingForEvent } from './EmptyState'

const FirstEventCard = lazy(() => import('@/features/onboarding/FirstEventCard'))
const waitingPollMs = 10_000

export function NoDataBanner({ href }: { href: string }) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-2 rounded-md bg-muted/50 px-3 py-2 text-sm" role="status">
      <span className="flex items-center gap-2 font-medium">
        <span aria-hidden="true" className="relative flex size-2.5">
          <span className="absolute inline-flex size-full rounded-full bg-amber-500 opacity-75 motion-safe:animate-ping" />
          <span className="relative inline-flex size-2.5 rounded-full bg-amber-500" />
        </span>
        {uiFlows.install.noDataWaiting}
      </span>
      <Link className="font-medium text-foreground underline underline-offset-4 hover:underline" to={href}>
        {uiFlows.install.viewSteps}<span aria-hidden="true"> →</span>
      </Link>
    </div>
  )
}

/**
 * Shown while the site has never received an event (its install status, not the selected
 * period, decides). It polls, and when the first event lands it refreshes the dashboard data.
 */
export function DashboardNoDataBanner({ siteId, orgId, href, enabled = true, mayBeNew, canManage, firstEvent, children, setup }: {
  siteId: number
  orgId?: number
  href: string
  enabled?: boolean
  mayBeNew?: boolean
  canManage: boolean
  firstEvent?: FirstEventOptions
  children?: ReactNode
  setup?: (fallback: ReactNode) => ReactNode
}) {
  const queryClient = useQueryClient()
  const status = useQuery({
    queryKey: ['tracking-status', siteId],
    queryFn: () => privateRequest<ManagedSite>('GET', `/api/private/sites/${siteId}`, { orgId }),
    enabled: enabled && orgId !== undefined,
    refetchInterval: (query) => (query.state.data?.install_status === 'waiting' ? waitingPollMs : false),
  })
  const installStatus = status.data?.install_status
  const waiting = enabled && installStatus === 'waiting'
  const hasImport = status.data?.has_completed_import
  const imports = useQuery({
    queryKey: importKeys.list(siteId),
    queryFn: () => importsApi.list(siteId, orgId!),
    enabled: waiting && hasImport === undefined && canManage && orgId !== undefined,
    retry: false,
  })
  const knownEmpty = hasImport === undefined
    ? canManage && orgId !== undefined && imports.isSuccess && imports.data.every((item) => item.status !== 'completed')
    : !hasImport

  const [waitingSite, setWaitingSite] = useState<number>()
  const [settled, setSettled] = useState(false)
  useEffect(() => {
    if (waiting || waitingSite !== siteId) {
      setWaitingSite(waiting ? siteId : undefined)
      setSettled(false)
    }
  }, [waiting, siteId, waitingSite])

  useEffect(() => {
    if (waiting && hasImport && waitingSite === siteId) {
      void queryClient.invalidateQueries({ queryKey: ['stats', siteId] })
    }
  }, [waiting, hasImport, waitingSite, siteId, queryClient])

  const arrived = enabled && waitingSite === siteId && installStatus !== undefined && !waiting
  const refreshing = arrived && !settled
  useEffect(() => {
    if (!refreshing) return
    const queryKey = ['stats', siteId]
    const refresh = () => void queryClient.invalidateQueries({ queryKey })
    // The event can arrive several seconds before its visit is written.
    // Imported visitors are there from the start and say nothing about it, so then all refreshes are made.
    const unsubscribe = !knownEmpty ? undefined : queryClient.getQueryCache().subscribe((event) => {
      if (event.type !== 'updated' || event.action.type !== 'success') return
      const [kind, id] = event.query.queryKey
      if (kind !== 'stats' || id !== siteId) return
      const data = event.query.state.data as { totals?: { visitors?: number } } | undefined
      if ((data?.totals?.visitors ?? 0) > 0) setSettled(true)
    })
    const deadline = Date.now() + 30_000
    refresh()
    const timer = window.setInterval(() => {
      refresh()
      if (Date.now() >= deadline) setSettled(true)
    }, 5_000)
    return () => {
      window.clearInterval(timer)
      unsubscribe?.()
    }
  }, [refreshing, knownEmpty, queryClient, siteId])

  if (firstEvent && enabled && orgId !== undefined) {
    const loading = <p role="status" className="rounded-lg bg-card p-5 text-sm text-muted-foreground">{en.loadingDashboard}</p>
    // Only before the first answer: the dashboard asks for the same status, and hiding it on every retry would mount it without end.
    if (mayBeNew && (!status.isFetched || (waiting && hasImport === undefined && canManage && !imports.isFetched))) return loading
    if (waiting && knownEmpty) {
      return (
        <Suspense fallback={loading}>
          <FirstEventCard {...firstEvent} orgId={orgId} siteId={siteId} allowedHosts={status.data?.allowed_hosts} href={href} />
        </Suspense>
      )
    }
  }

  const fallback = waiting ? <NoDataBanner href={href} /> : null
  return (
    <WaitingForEvent.Provider value={knownEmpty && (waiting || refreshing)}>
      {setup ? setup(fallback) : fallback}
      {arrived ? <p role="status" className="rounded-md bg-muted/50 px-3 py-2 text-sm font-medium">{uiFlows.install.firstEvent}</p> : null}
      {children}
    </WaitingForEvent.Provider>
  )
}
