import { QueryClient } from '@tanstack/react-query'

import { retryQuery } from './apiProblem'

export const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      staleTime: 30_000,
      retry: retryQuery,
    },
  },
})
