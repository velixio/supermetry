import type { ComponentProps } from 'react'
import { useCapability, AccessDenied } from '@/lib/authorization'
import { useCallback } from 'react'

import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'

import type { FetchCSS } from './css-rehydrate'
import { ReplayPlayer } from './ReplayPlayer'
import { getReplayCSS, getReplayData } from '@/lib/replay-api'
import { pagesSiteReplay } from '@/messages/pagesSiteReplay'

function ReplayPlayerPageContent({ siteId, sessionId }: { siteId: number; sessionId: string }) {
  const load = useCallback((signal: AbortSignal) => getReplayData(siteId, sessionId, signal), [siteId, sessionId])
  const fetchCSS = useCallback<FetchCSS>((hash, signal, arrived) => getReplayCSS(siteId, hash, signal, arrived), [siteId])
  return (
    <PageContainer className="min-h-[calc(100dvh-10rem)]">
      <PageHeader title={pagesSiteReplay.playerPage.title} description={pagesSiteReplay.playerPage.session(sessionId)} />
      <ReplayPlayer load={load} fetchCSS={fetchCSS} />
    </PageContainer>
  )
}

export function ReplayPlayerPage(props: ComponentProps<typeof ReplayPlayerPageContent>) {
  const allowed = useCapability('replay.read')
  if (!allowed) return <AccessDenied subject={pagesSiteReplay.deniedSubject} />
  return <ReplayPlayerPageContent {...props} />
}
