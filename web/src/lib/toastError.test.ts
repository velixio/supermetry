import { QueryClient, useMutation, QueryClientProvider } from '@tanstack/react-query'
import { renderHook, waitFor } from '@testing-library/react'
import { createElement, type ReactNode } from 'react'
import { toast } from 'sonner'
import { beforeEach, expect, it, vi } from 'vitest'

import { ApiProblem } from './apiProblem'
import { toastError } from './toastError'

vi.mock('sonner', () => ({ toast: { error: vi.fn() } }))
beforeEach(() => vi.mocked(toast.error).mockClear())

it.each([
  [new ApiProblem(401, { detail: 'valid authentication is required' }), 'valid authentication is required'],
  [{ type: 'about:blank', title: 'Conflict', status: 409 }, 'Conflict'],
])('shows the failure of a background save', async (error, text) => {
  const wrapper = ({ children }: { children: ReactNode }) => createElement(QueryClientProvider, { client: new QueryClient() }, children)
  const { result } = renderHook(() => useMutation<void, { message?: string }>({ mutationFn: () => Promise.reject(error), onError: toastError }), { wrapper })
  result.current.mutate()
  await waitFor(() => expect(toast.error).toHaveBeenCalledExactlyOnceWith(text))
})

it('says nothing about a request that a sign-out stopped', () => {
  toastError(new DOMException('Session changed', 'AbortError'))
  expect(toast.error).not.toHaveBeenCalled()
})
