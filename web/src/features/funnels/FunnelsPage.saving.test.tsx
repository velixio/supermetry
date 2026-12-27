import '@testing-library/jest-dom/vitest'

import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

const { create, builder } = vi.hoisted(() => ({ create: vi.fn(), builder: { submit: undefined as undefined | ((steps: unknown[]) => Promise<void>), label: undefined as string | undefined } }))

vi.mock('./api', () => ({
  useFunnels: () => ({ data: [{ id: 1, name: 'First', steps: [] }, { id: 2, name: 'Second', steps: [] }] }),
  useCreateFunnel: () => ({ isPending: false, mutateAsync: create }),
  useUpdateFunnel: () => ({ isPending: false, mutateAsync: vi.fn() }),
  useDeleteFunnel: () => ({ mutateAsync: vi.fn() }),
  useFunnelResult: () => ({ data: undefined }),
}))
vi.mock('./FunnelBuilder', () => ({
  FunnelBuilder: ({ onSubmit, saveLabel }: { onSubmit: (steps: unknown[]) => Promise<void>; saveLabel?: string }) => { builder.submit = onSubmit; builder.label = saveLabel; return null },
}))

import { FunnelsPage } from './FunnelsPage'

afterEach(() => { cleanup(); vi.clearAllMocks() })
const range = { from: '2026-10-01', to: '2026-10-07' }

it('stays on the funnel that was opened while a new one was saved', async () => {
  let done = (_: { id: number }) => undefined as void
  create.mockReturnValue(new Promise((resolve) => { done = resolve }))
  render(<FunnelsPage siteId={7} dateRange={range} />)

  fireEvent.click(screen.getByRole('button', { name: 'New funnel' }))
  let saving: Promise<void> | undefined
  act(() => { saving = builder.submit!([]) })
  fireEvent.click(screen.getByRole('button', { name: 'Second' }))
  await act(async () => { done({ id: 1 }); await saving })

  expect(screen.getByRole('button', { name: 'Second' })).toHaveAttribute('aria-pressed', 'true')
  expect(screen.getByRole('button', { name: 'First' })).toHaveAttribute('aria-pressed', 'false')
})

it('lets a viewer look at a funnel without saving it', async () => {
  render(<FunnelsPage siteId={7} dateRange={range} canEdit={false} />)
  expect(screen.queryByRole('button', { name: /delete/i })).toBeNull()
  expect(screen.queryByLabelText('Funnel name')).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: 'Steps' }))
  expect(builder.label).toBe('Show result')
  await act(async () => { await builder.submit!([]) })
  expect(create).not.toHaveBeenCalled()
})
