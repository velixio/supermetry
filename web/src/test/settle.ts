import { notifyManager, type QueryClient } from '@tanstack/react-query'
import type { AnyRouter } from '@tanstack/react-router'
import { act } from '@testing-library/react'

// Query results reach the components at once, not through a timer that a busy machine delays.
notifyManager.setScheduler(queueMicrotask)

/**
 * Waits until the router has loaded its route and no query or mutation is running, so that a test can look at the
 * page once. `findByRole` looks again after every change of the document, which costs seconds on a large page when
 * the machine is busy, and it gives up after one second of clock time, ready or not.
 *
 * It does not see timers, streams, requests outside React Query or parts that are loaded lazily. Wait for those with
 * `findBy` or `waitFor`, or import the lazy part in the test.
 */
export async function settle({ router, client }: { router?: AnyRouter; client?: QueryClient }): Promise<void> {
  const busy = () => (client?.isFetching() ?? 0) + (client?.isMutating() ?? 0) > 0 || router?.state.status === 'pending'
  if (router && !router.state.resolvedLocation) await act(async () => { await router.load() })
  let quiet = 0
  // Twice, because the answer of one query can start the next one.
  for (let round = 0; quiet < 2; round++) {
    if (round === 1_000) throw new Error('The page never comes to rest: a request is not answered or repeats without end.')
    await act(async () => { await new Promise((resolve) => setTimeout(resolve)) })
    quiet = busy() ? 0 : quiet + 1
  }
}
