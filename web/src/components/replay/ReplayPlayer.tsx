import { useEffect, useRef, useState } from 'react'

import { Button } from '@/components/ui/button'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
import type { ReplayData } from '@/lib/replay-api'
import { pagesSiteReplay } from '@/messages/pagesSiteReplay'
import { uiFlows } from '@/messages/uiFlows'

import { rehydrateCSS, type FetchCSS } from './css-rehydrate'
import { fitReplayViewport, type ReplaySize } from './replay-fit'

import './ReplayPlayer.css'

// Matches .rr-controller's height in ReplayPlayer.css (raised from rrweb's 80px
// so the larger play/pause button fits).
const controllerHeight = 96

export type ReplayPlayerHandle = {
  goto: (milliseconds: number) => void
  destroy?: () => void
  resize?: (stage: ReplaySize) => void
}

export type MountPlayer = (
  target: HTMLElement,
  events: unknown[],
) => void | (() => void) | ReplayPlayerHandle | Promise<void | (() => void) | ReplayPlayerHandle>

async function mountRRWebPlayer(target: HTMLElement, events: unknown[]): Promise<ReplayPlayerHandle> {
  await import('rrweb-player/dist/style.css')
  const { default: RRWebPlayer } = await import('rrweb-player')
  let stage = readElementSize(target)
  let viewport = initialViewport(events)
  const frameHeight = Math.max(1, stage.height - controllerHeight)
  const player = new RRWebPlayer({
    target,
    props: {
      events: events as never[],
      width: Math.max(1, stage.width),
      height: frameHeight,
      maxScale: 0,
    },
  })
  const instance = player as unknown as {
    $destroy?: () => void
    $set: (props: { width: number; height: number; maxScale: number }) => void
    addEventListener: (event: string, handler: (size: unknown) => void) => void
    goto: (milliseconds: number) => void
    triggerResize: () => void
  }
  labelPlayButton(target, 'playing')
  instance.addEventListener('ui-update-player-state', (event) => {
    const state = (event as { payload?: unknown } | undefined)?.payload
    if (state === 'playing' || state === 'paused') labelPlayButton(target, state)
  })

  const fit = () => {
    const height = Math.max(1, stage.height - controllerHeight)
    instance.$set({ width: Math.max(1, stage.width), height, maxScale: 0 })
    instance.triggerResize()
    const wrapper = target.querySelector<HTMLElement>('.replayer-wrapper')
    if (!wrapper || !viewport) return
    const result = fitReplayViewport(viewport, { width: stage.width, height })
    wrapper.style.transform = `scale(${result.scale}) translate(-50%, -50%)`
    target.dataset.replayScale = String(result.scale)
    target.dataset.replayViewportWidth = String(viewport.width)
    target.dataset.replayViewportHeight = String(viewport.height)
  }

  instance.addEventListener('resize', (next) => {
    const size = replaySize(next)
    if (!size) return
    viewport = size
    fit()
  })
  fit()

  return {
    goto: (milliseconds) => instance.goto(milliseconds),
    resize: (nextStage) => {
      stage = nextStage
      fit()
    },
    destroy: () => {
      instance.$destroy?.()
      target.replaceChildren()
    },
  }
}

export function ReplayPlayer({
  load,
  fetchCSS,
  mountPlayer = mountRRWebPlayer,
  onReady,
}: {
  load: (signal: AbortSignal) => Promise<ReplayData>
  fetchCSS?: FetchCSS
  mountPlayer?: MountPlayer
  onReady?: (player: ReplayPlayerHandle | null) => void
}) {
  const target = useRef<HTMLDivElement>(null)
  const [state, setState] = useState<{ loading: boolean; error?: string; truncated: boolean; unstyled?: boolean }>({ loading: true, truncated: false })
  const [attempt, setAttempt] = useState(0)
  const sheets = useRef(new Map<string, string>()) // those that arrived, for the next try

  useEffect(() => {
    const controller = new AbortController()
    let disposed = false
    let destroy: void | (() => void)
    void load(controller.signal)
      .then(async (data) => {
        if (disposed || !target.current) return
        const { events, complete } = fetchCSS ? await rehydrateCSS(data.events, fetchCSS, { signal: controller.signal, sheets: sheets.current }) : { events: data.events, complete: true }
        if (disposed || !target.current) return
        if (complete) sheets.current.clear()
        const mounted = await mountPlayer(target.current, events)
        const player = typeof mounted === 'function' || !mounted ? undefined : mounted
        if (typeof mounted === 'function') {
          destroy = mounted
        } else if (player) {
          destroy = player.destroy
          const element = target.current
          const observer = typeof ResizeObserver === 'undefined' ? undefined : new ResizeObserver((entries) => {
            const entry = entries[0]
            if (entry) player.resize?.({ width: entry.contentRect.width, height: entry.contentRect.height })
          })
          observer?.observe(element)
          player.resize?.(readElementSize(element))
          const destroyPlayer = destroy
          destroy = () => {
            observer?.disconnect()
            destroyPlayer?.()
          }
          onReady?.(player)
        }
        if (!disposed) setState({ loading: false, truncated: data.truncated, unstyled: !complete })
      })
      .catch((error: unknown) => {
        if (!disposed && !(error instanceof DOMException && error.name === 'AbortError')) {
          // A TypeError is a broken connection; its text is the browser's own, in English.
          const readable = error instanceof Error && !(error instanceof TypeError)
          setState({ loading: false, truncated: false, error: readable ? error.message : pagesSiteReplay.player.loadFailed })
        }
      })
    return () => {
      disposed = true
      controller.abort()
      onReady?.(null)
      destroy?.()
    }
  }, [attempt, fetchCSS, load, mountPlayer, onReady])

  const retry = () => {
    setState({ loading: true, truncated: false })
    setAttempt((current) => current + 1)
  }

  return (
    <div className="flex h-full min-h-0 min-w-0 flex-1 flex-col gap-4">
      {state.loading ? <Skeleton aria-label={pagesSiteReplay.player.loading} className="h-96 w-full" /> : null}
      {state.error ? <Card role="alert"><CardHeader><CardTitle>{pagesSiteReplay.player.unavailable}</CardTitle></CardHeader><CardContent className="flex flex-col items-start gap-3"><p>{state.error}</p><Button type="button" variant="outline" onClick={retry}>{uiFlows.common.retry}</Button></CardContent></Card> : null}
      {state.truncated ? <Card role="status"><CardHeader><CardTitle>{pagesSiteReplay.player.truncatedTitle}</CardTitle></CardHeader><CardContent>{pagesSiteReplay.player.truncated}</CardContent></Card> : null}
      {state.unstyled ? <Card role="status"><CardHeader><CardTitle>{pagesSiteReplay.player.unstyledTitle}</CardTitle></CardHeader><CardContent className="flex flex-col items-start gap-3"><p>{pagesSiteReplay.player.unstyled}</p><Button type="button" variant="outline" onClick={retry}>{uiFlows.common.retry}</Button></CardContent></Card> : null}
      <div
        ref={target}
        data-testid="replay-stage"
        className="replay-player min-h-72 w-full flex-1 overflow-hidden rounded-lg bg-muted"
      />
    </div>
  )
}

/** rrweb's play/pause button is icon-only; give it a name that follows its state. */
function labelPlayButton(target: HTMLElement, state: 'playing' | 'paused') {
  const button = target.querySelector<HTMLButtonElement>('.rr-controller__btns button:first-child')
  if (!button) return
  const label = state === 'playing' ? pagesSiteReplay.player.pause : pagesSiteReplay.player.play
  button.setAttribute('aria-label', label)
  button.title = label
  button.dataset.replayPlay = state
}

function readElementSize(element: HTMLElement): ReplaySize {
  const rect = element.getBoundingClientRect()
  return { width: rect.width || element.clientWidth, height: rect.height || element.clientHeight }
}

function replaySize(value: unknown): ReplaySize | undefined {
  if (!value || typeof value !== 'object') return undefined
  const { width, height } = value as { width?: unknown; height?: unknown }
  if (typeof width !== 'number' || typeof height !== 'number' || width <= 0 || height <= 0) return undefined
  return { width, height }
}

function initialViewport(events: unknown[]): ReplaySize | undefined {
  for (const event of events) {
    if (!event || typeof event !== 'object') continue
    const candidate = event as { type?: unknown; data?: unknown }
    if (candidate.type !== 4) continue
    const size = replaySize(candidate.data)
    if (size) return size
  }
  return undefined
}
