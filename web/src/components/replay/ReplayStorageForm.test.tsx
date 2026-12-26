import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { ReplayStorageForm } from './ReplayStorageForm'

afterEach(cleanup)

describe('ReplayStorageForm', () => {
  it('asks whether existing replays should be migrated and offers both actions', () => {
    render(
      <ReplayStorageForm
        settings={{
          backend: { value: 'disk', locked: false },
          dir: { value: '/var/lib/supermetry/replay', locked: false },
          s3: { value: { endpoint: '', bucket: '', region: '', access_key: '', prefix: '', secret_key_set: false }, locked: false },
        }}
        saving={false}
        onSave={vi.fn()}
      />,
    )

    fireEvent.change(screen.getByLabelText('Replay directory'), { target: { value: '/mnt/replays' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save storage settings' }))

    expect(screen.getByRole('alertdialog', { name: 'Move existing recordings and release files?' })).toBeVisible()
    expect(screen.getByRole('button', { name: 'Migrate in background' })).toBeVisible()
    expect(screen.getByRole('button', { name: 'Leave in place' })).toBeVisible()
  })

  it('saves without the question if the place stays the same', () => {
    const onSave = vi.fn()
    render(
      <ReplayStorageForm
        settings={{
          backend: { value: 's3', locked: false },
          dir: { value: '/var/lib/supermetry/replay', locked: false },
          s3: { value: { endpoint: 'https://s3.example.com', bucket: 'replays', region: 'eu', access_key: 'old', prefix: '', secret_key_set: true }, locked: false },
        }}
        saving={false}
        onSave={onSave}
      />,
    )

    fireEvent.change(screen.getByLabelText('access key'), { target: { value: 'new' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save storage settings' }))

    expect(screen.queryByRole('alertdialog')).toBeNull()
    expect(onSave).toHaveBeenCalledWith(expect.anything(), false)
  })

  it('says that leaving the files also ends the use of an older storage', () => {
    render(
      <ReplayStorageForm
        settings={{
          backend: { value: 'disk', locked: false },
          dir: { value: '/mnt/new', locked: false },
          s3: { value: { endpoint: '', bucket: '', region: '', access_key: '', prefix: '', secret_key_set: false }, locked: false },
          old_storage: { backend: 'disk', place: '/mnt/old', state: 'files_left', files: 2, not_copied: 2, refused_files: 0, failed_files: 0, failed_names: [], other_files: 0, other_names: [] },
        }}
        saving={false}
        onSave={vi.fn()}
      />,
    )

    fireEvent.change(screen.getByLabelText('Replay directory'), { target: { value: '/mnt/third' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save storage settings' }))
    expect(screen.getByRole('alertdialog')).toHaveTextContent('also ends the use of /mnt/old')
  })
})
