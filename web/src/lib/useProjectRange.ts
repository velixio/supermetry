import { useSyncExternalStore } from 'react'

import { rangeForDay, siteDate, type Period } from './search'

function subscribe(check: () => void) {
  // Check at minute boundaries even in zones with fractional-hour offsets.
  let timer: number
  function schedule() {
    timer = window.setTimeout(() => {
      schedule()
      check()
    }, 60_000 - Date.now() % 60_000)
  }
  schedule()
  window.addEventListener('focus', check)
  document.addEventListener('visibilitychange', check)
  return () => {
    window.clearTimeout(timer)
    window.removeEventListener('focus', check)
    document.removeEventListener('visibilitychange', check)
  }
}

export function useProjectRange(period: Period, timeZone: string) {
  const today = useSyncExternalStore(subscribe, () => siteDate(timeZone, new Date()))
  return rangeForDay(period, today)
}
