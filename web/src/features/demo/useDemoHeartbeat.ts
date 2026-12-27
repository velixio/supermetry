import { useEffect } from 'react'

import { heartbeatDemo } from './api'

export function isNotFound(error: unknown): boolean {
  return typeof error === 'object' && error !== null && 'status' in error && error.status === 404
}

export function useDemoHeartbeat(siteId: number) {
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
