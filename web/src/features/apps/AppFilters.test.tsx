import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { privateRequest } = vi.hoisted(() => ({ privateRequest: vi.fn() }))
vi.mock('@/features/settings/privateApi', () => ({ privateRequest }))

import { AppFilters } from './AppFilters'
import type { AppSearch } from './search'

function setup(search: AppSearch) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const page = (next: AppSearch) => <QueryClientProvider client={client}><AppFilters siteId={7} timezone="UTC" search={next} onSearch={vi.fn()} /></QueryClientProvider>
  const { rerender } = render(page(search))
  return (next: AppSearch) => rerender(page(next))
}

describe('AppFilters', () => {
  beforeEach(() => { vi.clearAllMocks(); privateRequest.mockResolvedValue({ releases: [{ release: '1.2.0' }] }) })
  afterEach(cleanup)

  it('asks for the releases only when somebody goes to the release menu', async () => {
    const show = setup({ period: '30d' })
    const menu = screen.getByRole('combobox', { name: 'Release' })
    expect(privateRequest).not.toHaveBeenCalled()
    fireEvent.focus(menu)
    await waitFor(() => expect(privateRequest).toHaveBeenCalledTimes(1))
    expect(privateRequest.mock.calls[0][1]).toContain('/releases?')
    show({ period: '7d' })
    expect(privateRequest).toHaveBeenCalledTimes(1)
    fireEvent.pointerEnter(menu)
    await waitFor(() => expect(privateRequest).toHaveBeenCalledTimes(2))
    expect(privateRequest.mock.calls[1][1]).not.toBe(privateRequest.mock.calls[0][1])
  })

  it('asks again when the release list was refused', async () => {
    privateRequest.mockRejectedValueOnce(new Error('busy'))
    setup({ period: '30d' })
    const menu = screen.getByRole('combobox', { name: 'Release' })
    fireEvent.focus(menu)
    await waitFor(() => expect(privateRequest).toHaveBeenCalledTimes(1))
    await waitFor(() => { fireEvent.pointerEnter(menu); expect(privateRequest).toHaveBeenCalledTimes(2) })
  })

  it('shows the environment of the address when it changes', () => {
    const show = setup({ period: '30d', environment: 'production' })
    const field = screen.getByRole('textbox')
    fireEvent.change(field, { target: { value: 'stag' } })
    expect(field).toHaveValue('stag')
    show({ period: '30d', environment: 'beta' })
    expect(field).toHaveValue('beta')
    show({ period: '30d' })
    expect(field).toHaveValue('')
  })
})
