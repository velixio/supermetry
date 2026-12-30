import '@testing-library/jest-dom/vitest'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { copyText } from '@/lib/clipboard'
import { InstallationValue } from './InstallationValue'

vi.mock('@/lib/clipboard', () => ({ copyText: vi.fn() }))
afterEach(cleanup)
const row = (value: string) => <InstallationValue label="DSN" value={value} copyLabel="Copy DSN" />

it('clears copy feedback on a new value and ignores late clipboard results', async () => {
  vi.mocked(copyText).mockResolvedValueOnce(true)
  const { rerender } = render(row('first'))
  fireEvent.click(screen.getByRole('button'))
  expect(await screen.findByRole('status')).toHaveTextContent('Copied')
  rerender(row('second'))
  expect(screen.queryByRole('status')).toBeNull()
  let finish!: (result: boolean) => void
  const pending = new Promise<boolean>((resolve) => { finish = resolve })
  vi.mocked(copyText).mockReturnValueOnce(pending)
  fireEvent.click(screen.getByRole('button'))
  rerender(row('third'))
  await act(async () => { finish(true) })
  expect(screen.queryByRole('status')).toBeNull()
})
