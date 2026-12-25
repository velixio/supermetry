import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { OldReplayStorage } from './OldReplayStorage'

afterEach(cleanup)

describe('OldReplayStorage', () => {
  it('names the storage and stops its use only after the confirmation', () => {
    const onStop = vi.fn()
    render(<OldReplayStorage stopping={false} storage={{ backend: 'disk', place: '/mnt/old', state: 'files_left', files: 3 }} onStop={onStop} />)

    expect(screen.getByText(/3 files were left in \/mnt\/old/)).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'Stop using the old storage' }))
    const dialog = screen.getByRole('alertdialog', { name: 'Stop using the old storage?' })
    expect(dialog).toHaveTextContent('no longer reads or deletes anything in /mnt/old')
    expect(dialog).toHaveTextContent('delete them by hand')
    expect(dialog).toHaveTextContent('cannot be undone')
    expect(onStop).not.toHaveBeenCalled()

    fireEvent.click(screen.getByRole('button', { name: 'Stop using the old storage' }))
    expect(onStop).toHaveBeenCalledWith('/mnt/old')
  })

  it.each([
    ['not_begun', /begins about five minutes/, false],
    ['moving', /still being moved from \/mnt\/old/, false],
    ['unreachable', /cannot use \/mnt\/old/, true],
  ] as const)('offers the action only if the move does not go on by itself: %s', (state, text, offered) => {
    render(<OldReplayStorage stopping={false} storage={{ backend: 'disk', place: '/mnt/old', state, files: 0 }} onStop={vi.fn()} />)
    expect(screen.getByText(text)).toBeVisible()
    expect(screen.queryAllByRole('button', { name: 'Stop using the old storage' })).toHaveLength(offered ? 1 : 0)
  })

  it('does not name a place that cannot be read', () => {
    render(<OldReplayStorage stopping={false} storage={{ backend: 'unknown', place: 'unknown', state: 'unreachable', files: 0 }} onStop={vi.fn()} />)
    expect(screen.getByText(/cannot use \(unknown\)/)).toBeVisible()
  })
})
