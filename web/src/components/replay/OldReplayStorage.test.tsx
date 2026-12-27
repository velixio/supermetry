import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { OldReplayStorage } from './OldReplayStorage'

afterEach(cleanup)

describe('OldReplayStorage', () => {
  it('names the storage and stops its use only after the confirmation', () => {
    const onStop = vi.fn()
    render(<OldReplayStorage stopping={false} storage={{ backend: 'disk', place: '/mnt/old', state: 'files_left', files: 3, not_copied: 3, refused_files: 0, failed_files: 0, failed_names: [], other_files: 0, other_names: [] }} onStop={onStop} />)

    expect(screen.getByText(/3 files were left in \/mnt\/old/)).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'Stop using the old storage' }))
    const dialog = screen.getByRole('alertdialog', { name: 'Stop using the old storage?' })
    expect(dialog).toHaveTextContent('shows no recordings and release files from /mnt/old any more')
    expect(dialog).toHaveTextContent('listed under “Storages used before”, and what is deleted is deleted there too')
    expect(dialog).toHaveTextContent('You see them again only if you save /mnt/old as the storage again.')
    expect(dialog).toHaveTextContent('Not in the new storage: 3 files.')
    expect(onStop).not.toHaveBeenCalled()

    fireEvent.click(screen.getByRole('button', { name: 'Stop using the old storage' }))
    expect(onStop).toHaveBeenCalledWith('/mnt/old', 3)
  })

  it.each([
    ['not_begun', /begins about five minutes/, false],
    ['moving', /still being moved from \/mnt\/old/, false],
    ['unreachable', /cannot use \/mnt\/old/, true],
    ['refuses_deletions', /All files in \/mnt\/old are also in the new storage/, true],
  ] as const)('offers the action only if the move does not go on by itself: %s', (state, text, offered) => {
    render(<OldReplayStorage stopping={false} storage={{ backend: 'disk', place: '/mnt/old', state, files: 0, not_copied: 0, refused_files: 0, failed_files: 0, failed_names: [], other_files: 0, other_names: [] }} onStop={vi.fn()} />)
    expect(screen.getByText(text)).toBeVisible()
    expect(screen.queryAllByRole('button', { name: 'Stop using the old storage' })).toHaveLength(offered ? 1 : 0)
  })

  it('does not name a place that cannot be read', () => {
    render(<OldReplayStorage stopping={false} storage={{ backend: 'unknown', place: 'unknown', state: 'unreachable', files: 0, not_copied: null, refused_files: 0, failed_files: 0, failed_names: [], other_files: 0, other_names: [] }} onStop={vi.fn()} />)
    expect(screen.getByText(/cannot use \(unknown\)/)).toBeVisible()
  })

  it.each([
    [2, 'Not copied to the new storage yet: 2 files.', 'Not in the new storage: 2 files.'],
    [0, null, 'At the last comparison, all files there were also in the new storage.'],
    [null, 'It is not known how many files there are not copied', 'It is not known how many of the files there are missing'],
  ])('says before a storage is given up what is missing in the new one: %s', (not_copied, onPage, inDialog) => {
    render(<OldReplayStorage stopping={false} storage={{ backend: 'disk', place: '/mnt/old', state: 'unreachable', files: 0, not_copied, refused_files: 0, failed_files: 0, failed_names: [], other_files: 0, other_names: [] }} onStop={vi.fn()} />)
    if (onPage) expect(screen.getByText(new RegExp(onPage))).toBeVisible()
    else expect(screen.queryByText(/Not copied|not known/)).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Stop using the old storage' }))
    expect(screen.getByRole('alertdialog')).toHaveTextContent(inDialog)
  })

  it('names the files that the new storage has with another content', () => {
    render(<OldReplayStorage stopping={false} storage={{ backend: 'disk', place: '/mnt/old', state: 'files_left', files: 2, not_copied: 2, refused_files: 0, failed_files: 0, failed_names: [], other_files: 2, other_names: ['difs/1/abc', 'chunks/def'] }} onStop={vi.fn()} />)
    expect(screen.getByText(/Not moved: 2 files, because the new storage has another content under the same name: difs\/1\/abc, chunks\/def\./)).toBeVisible()
  })

  it('names the files that cannot be moved and the way out', () => {
    render(<OldReplayStorage stopping={false} storage={{ backend: 'disk', place: '/mnt/old', state: 'moving', files: 0, not_copied: 3, refused_files: 5, failed_files: 3, failed_names: ['replay/1/2026-10-08/ (2)', 'difs/1/abc'], other_files: 0, other_names: [] }} onStop={vi.fn()} />)
    expect(screen.getByText('Not copied to the new storage yet: 3 files.')).toBeVisible()
    expect(screen.getByText('3 files could not be moved: replay/1/2026-10-08/ (2), difs/1/abc. The server tries again.')).toBeVisible()
    expect(screen.getByText(/\/mnt\/old refuses to delete 5 files/)).toBeVisible()
    expect(screen.getByText(/only “Leave in place” ends the move/)).toBeVisible()
    expect(screen.queryByRole('button')).not.toBeInTheDocument()
  })
})
