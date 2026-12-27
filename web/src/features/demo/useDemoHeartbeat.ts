import { useEffect } from 'react'

import { heartbeatDemo } from './api'

function responseStatus(error: unknown) {
  return typeof error === 'object' && error !== null && 'status' in error ? error.status : undefined
}

export function isNotFound(error: unknown): boolean {
  return responseStatus(error) === 404
}

export function useDemoHeartbeat(siteId: number, orgId: number) {
  useEffect(() => {
    let timer: ReturnType<typeof setInterval> | undefined
    let stopped = false
    const stop = () => {
      if (timer !== undefined) clearInterval(timer)
      timer = undefined
    }
    const send = () => {
      void heartbeatDemo(siteId, orgId).catch((error: unknown) => {
        const status = responseStatus(error)
        if (typeof status === 'number' && status >= 400 && status < 500 && status !== 429) {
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
  }, [siteId, orgId])
}
