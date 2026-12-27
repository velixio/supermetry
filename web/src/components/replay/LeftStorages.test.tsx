import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { toast } from 'sonner'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import {
  addLeftStorage, confirmLeftStorage, confirmLeftStorageFilesGone, dismissEarlierStorage, getLeftStorages, removeLeftStorage, ReplayApiError, setLeftStorageKeys,
  type LeftStorage,
} from '@/lib/replay-api'

import { LeftStorages } from './LeftStorages'

vi.mock('sonner', () => ({ toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() } }))
vi.mock('@/lib/replay-api', async (original) => ({
  ...(await original<typeof import('@/lib/replay-api')>()),
  addLeftStorage: vi.fn(),
  confirmLeftStorage: vi.fn(),
  confirmLeftStorageFilesGone: vi.fn(),
  dismissEarlierStorage: vi.fn(),
  getLeftStorages: vi.fn(),
  removeLeftStorage: vi.fn(),
  setLeftStorageKeys: vi.fn(),
}))

beforeEach(() => vi.resetAllMocks())
afterEach(() => { cleanup(); vi.unstubAllGlobals() })

const disk: LeftStorage = {
  id: 'a', backend: 'disk', place: '/mnt/old', left_at: '2026-10-01T10:00:00Z', reason: 'left_in_place', state: 'ok',
  secret_key_set: false, pending_deletions: 0, error: null, error_at: null, last_ok_at: '2026-12-20T10:00:00Z',
  files: null, unknown_files: null, unknown_bytes: null, counted_at: null, count_tried_at: null, kept_reason: null, vanished_kinds: [],
}
const s3: LeftStorage = { ...disk, id: 'b', backend: 's3', place: 'https://s3.test, bucket old', secret_key_set: true }

const list = (...storages: LeftStorage[]) => ({ storages, earlier: [] })

function show(...storages: LeftStorage[]) {
  vi.mocked(getLeftStorages).mockResolvedValue(list(...storages))
  return open()
}

function open() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['me'], { user: { password_set: true } })
  render(<QueryClientProvider client={client}><LeftStorages /></QueryClientProvider>)
  return client
}

const actions = async () => within((await screen.findAllByRole('listitem'))[0]!).queryAllByRole('button').map((button) => button.textContent)

const gone = 'This storage no longer exists'
const off = 'Take it off the list'
const confirm = 'Confirm this storage'
const keys = 'Enter new keys'
const filesGone = 'The files are really gone'

describe('LeftStorages', () => {
  it('has no section without a storage, only a way to add one', async () => {
    show()
    expect(await screen.findByRole('button', { name: 'Add a storage used before' })).toBeVisible()
    expect(screen.queryByRole('heading')).not.toBeInTheDocument()
  })

  it.each<[string, Partial<LeftStorage> & { backend?: 'disk' | 's3' }, string, RegExp, string[]]>([
    ['ok', {}, 'Deletions work', /still deletes in this storage what has to be deleted/, []],
    ['in use', { state: 'in_use' }, 'In use until the restart', /until its next restart/, []],
    ['a folder without a disk', { state: 'away', error: 'files_missing' }, 'Not available', /Is the disk mounted\?/, [gone]],
    ['a bucket that denies access', { backend: 's3', secret_key_set: true, state: 'away', error: 'access_denied' }, 'Not available', /denies access/, [keys, gone]],
    ['a bucket without keys', { backend: 's3', state: 'away', error: 'keys_missing' }, 'Not available', /keys of this storage are not stored/, [keys, gone]],
    ['no bucket', { backend: 's3', secret_key_set: true, state: 'away', error: 'bucket_missing' }, 'Not available', /bucket does not exist/, [gone]],
    ['no answer', { state: 'away', error: 'no_answer' }, 'Not available', /does not answer/, [gone]],
    ['a failure', { state: 'away', error: 'failed' }, 'Not available', /reported an error/, [gone]],
    ['unconfirmed', { state: 'unconfirmed', error: 'not_confirmed' }, 'Not confirmed', /deletes nothing there, also no files of deleted people/, [confirm, off]],
    ['unconfirmed without keys', { backend: 's3', state: 'unconfirmed', error: 'not_confirmed' }, 'Not confirmed', /Enter its keys first/, [keys, off]],
    ['of another installation', { state: 'unconfirmed', error: 'other_installation' }, 'Of another installation', /belongs to another installation/, [off]],
    ['refuses deletions', { state: 'refuses_deletions', error: 'access_denied' }, 'Refuses deletions', /last deletion there failed/, [off]],
    ['missing files', { state: 'away', error: 'files_vanished', kept_reason: 'files_vanished', vanished_kinds: ['replay'] }, 'Files missing', /earlier ones may not have reached the files/, [filesGone, off]],
    ['missing files in a bucket', { backend: 's3', secret_key_set: true, state: 'away', error: 'files_vanished', vanished_kinds: ['replay'] }, 'Files missing', /earlier ones may not have reached the files/, [filesGone, off]],
    ['missing files that only the count knows', { kept_reason: 'files_vanished' }, 'Files missing', /earlier ones may not have reached the files/, [off]],
    ['a server that could not check', { state: 'away', error: 'not_checked' }, 'Not available', /could not check its storages when it started.*Restart it/, []],
    ['a later server', { state: 'away', error: 'used_storage_changed' }, 'Not available', /a server that was started later uses another storage/, []],
    ['the disk of the storage in use', { state: 'away', error: 'used_storage_lost' }, 'Not available', /no longer has the ID of this installation/, []],
    ['a failure of the storage in use', { state: 'away', error: 'used_storage_failed' }, 'Not available', /the storage in use does not answer/, []],
    ['a bucket that refuses deletions', { backend: 's3', secret_key_set: true, state: 'refuses_deletions', error: 'access_denied' }, 'Refuses deletions', /last deletion there failed/, [keys, off]],
  ])('says what the state means and offers what fits: %s', async (_, change, badge, meaning, offered) => {
    show({ ...disk, ...change })
    expect(await actions()).toEqual(offered)
    expect(screen.getByText(badge)).toBeVisible()
    expect(screen.getByText(meaning)).toBeVisible()
    expect(screen.getByText(change.state !== undefined && change.state !== 'in_use' || change.kept_reason ? /1 storage needs your attention\. Until then, files of deleted people can remain there/ : 'Nothing needs your attention here.')).toBeVisible()
  })

  it('shows first what waits for the administrator', async () => {
    show(disk, { ...s3, state: 'away', error: 'no_answer' })
    const names = (await screen.findAllByRole('heading', { level: 3 })).map((heading) => heading.textContent)
    expect(names).toEqual([s3.place, disk.place])
  })

  it('says which waiting deletions the number has', async () => {
    show({ ...disk, state: 'away', error: 'no_answer', pending_deletions: 3, last_ok_at: null })
    expect(await screen.findByText('3 deletions of expired recordings and uploads (source maps, debug files) wait for this storage. Waiting deletions of people and projects are not counted here.')).toBeVisible()
    expect(screen.getByText('Not reached since it is on this list')).toBeVisible()
  })

  it('says that files it does not know stay there', async () => {
    show({ ...disk, files: 1200, unknown_files: 3, unknown_bytes: 2048, counted_at: '2026-12-21T10:00:00Z' })
    expect(await screen.findByText(/^3 files \(.+\) that Supermetry does not know\. Supermetry does not delete them\.$/)).toBeVisible()
    expect(screen.getByText(/^1,200 \(counted Dec 21, 2026/)).toBeVisible()
    expect(screen.queryByText(/leaves the list by itself/)).not.toBeInTheDocument()
  })

  it('says that a storage without files leaves the list, but only after a count', async () => {
    show({ ...disk, files: 0, unknown_files: 0, unknown_bytes: 0, counted_at: '2026-12-21T10:00:00Z' }, { ...disk, id: 'c', place: '/mnt/new' })
    expect(await screen.findAllByText(/leaves the list by itself/)).toHaveLength(1)
  })

  const counted = { files: 0, unknown_files: 0, unknown_bytes: 0, counted_at: '2026-12-21T10:00:00Z', count_tried_at: '2026-12-22T10:00:00Z' }

  it.each([
    ['not_readable', 'Not checked', /cannot list a part of this storage.*lost\+found\. If you are sure/, /in the part that Supermetry cannot list/],
    ['other_files', 'Deletions work', /files of something else.*Move them to another place, or take the storage off the list\.$/, /The other files stay/],
    ['count_unfinished', 'Not checked', /did not finish in time.*tries again once a day\. If you are sure/, /The last count did not succeed/],
    ['count_failed', 'Not checked', /The last count failed.*tries again once a day\. If you are sure/, /The last count did not succeed/],
  ] as const)('says why a storage stays on the list and lets it be taken off: %s', async (kept_reason, badge, sentence, warning) => {
    const kept: LeftStorage = { ...disk, ...counted, kept_reason }
    show(kept, { ...disk, id: 'c', place: '/mnt/first' })
    expect(await actions()).toEqual([off])
    const item = within(screen.getAllByRole('listitem')[0]!)
    expect(item.getByText('/mnt/old')).toBeVisible()
    expect(item.getByText(badge)).toHaveAttribute('data-variant', 'secondary')
    expect(item.getByText(sentence)).toBeVisible()
    expect(item.getByText('Last attempt to count').nextElementSibling).toHaveTextContent('Dec 22, 2026')
    // Neither a number that nobody has seen nor that all is well.
    expect(screen.queryByText(/^0 \(/)).not.toBeInTheDocument()
    expect(item.queryByText(/leaves the list by itself when|You do not have to do anything/)).not.toBeInTheDocument()
    expect(screen.queryByText('Nothing needs your attention here.')).not.toBeInTheDocument()
    fireEvent.click(item.getByRole('button', { name: off }))
    const dialog = screen.getByRole('alertdialog', { name: 'Take this storage off the list?' })
    expect(dialog).toHaveTextContent(warning)
    const take = within(dialog).getByRole('button', { name: 'Take off the list' })
    expect(take).toBeDisabled()
    fireEvent.change(within(dialog).getByLabelText('Type /mnt/old to confirm'), { target: { value: '/mnt/old' } })
    vi.mocked(removeLeftStorage).mockResolvedValue(list())
    fireEvent.click(take)
    await waitFor(() => expect(removeLeftStorage).toHaveBeenCalledExactlyOnceWith(kept))
  })

  it('keeps the number of an earlier count, with its time, when the last one failed', async () => {
    show({ ...disk, ...counted, files: 1200, kept_reason: 'count_failed' })
    expect(await screen.findByText(/^1,200 \(counted Dec 21, 2026/)).toBeVisible()
    expect(screen.getByText('Last attempt to count')).toBeVisible()
  })

  it('says the time of the last count only once', async () => {
    show({ ...disk, ...counted, files: 1200, count_tried_at: counted.counted_at, kept_reason: 'not_readable' })
    expect(await screen.findByText(/^1,200 \(counted Dec 21, 2026/)).toBeVisible()
    expect(screen.queryByText('Last attempt to count')).not.toBeInTheDocument()
  })

  it.each([[2, true], [0, false]])('needs attention for a storage in use only when deletions wait there: %s', async (pending_deletions, needed) => {
    show({ ...disk, state: 'in_use', error: 'used_storage_lost', pending_deletions })
    expect(await screen.findByText(/Is its disk mounted\?/)).toBeVisible()
    expect(screen.queryByText(/Deletions work there/)).not.toBeInTheDocument()
    expect(screen.queryByText(/1 storage needs your attention/) !== null).toBe(needed)
    expect(screen.getByText('In use until the restart')).toHaveAttribute('data-variant', needed ? 'destructive' : 'secondary')
  })

  const missing: LeftStorage = { ...disk, ...counted, files: 40, state: 'away', error: 'files_vanished', kept_reason: 'files_vanished', vanished_kinds: ['bundles', 'replay'], pending_deletions: 2 }

  it('says before the click what it means that missing files are gone', async () => {
    show(missing)
    expect(await screen.findByText('Files missing')).toHaveAttribute('data-variant', 'destructive')
    expect(screen.getByText('Folders without their files').nextElementSibling).toHaveTextContent('bundles, replay')
    expect(screen.getByText(/^40 \(counted/)).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: filesGone }))
    const dialog = screen.getByRole('alertdialog', { name: 'Are these files really gone?' })
    expect(dialog).toHaveTextContent('these folders of /mnt/old: bundles, replay. If they are on a disk, check first that it is mounted.')
    expect(dialog).toHaveTextContent('finished without deleting anything. Files that you moved, or on a disk that comes back later, have to be deleted by hand.')
    vi.mocked(confirmLeftStorageFilesGone).mockResolvedValue(list(disk))
    fireEvent.click(within(dialog).getByRole('button', { name: filesGone }))
    expect(await screen.findByText('Deletions work')).toBeVisible()
    expect(confirmLeftStorageFilesGone).toHaveBeenCalledExactlyOnceWith(missing)
    expect(toast.success).toHaveBeenCalledExactlyOnceWith('Supermetry no longer waits for these files.')
  })

  it.each([
    ['the files are there again', [disk], 1],
    ['the storage is off the list', [], 1],
    ['other files are missing', [{ ...missing, vanished_kinds: ['replay'] }], 0],
  ])('says why nothing happened, in a toast if the dialog is gone: %s', async (_, storages, toasts) => {
    show(missing)
    fireEvent.click(await screen.findByRole('button', { name: filesGone }))
    vi.mocked(getLeftStorages).mockResolvedValue(list(...storages))
    vi.mocked(confirmLeftStorageFilesGone).mockRejectedValue(new ReplayApiError(409, 'not the ones shown here', 'replay_left_kinds_changed'))
    fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: filesGone }))
    await waitFor(() => expect(getLeftStorages).toHaveBeenCalledTimes(2))
    if (toasts) await waitFor(() => expect(toast.error).toHaveBeenCalledExactlyOnceWith('not the ones shown here'))
    else {
      expect(await screen.findByRole('alert')).toHaveTextContent('not the ones shown here')
      expect(screen.getByRole('alertdialog')).toHaveTextContent('/mnt/old: replay.')
      expect(toast.error).not.toHaveBeenCalled()
    }
  })

  it.each(['away', 'unconfirmed', 'in_use'] as const)('says nothing of the count in the state %s, which is newer', async (state) => {
    show({ ...disk, ...counted, state, error: state === 'away' ? 'no_answer' : null, kept_reason: 'files_vanished' }, { ...disk, ...counted, id: 'c', place: '/mnt/c', state })
    await screen.findAllByRole('listitem')
    expect(screen.queryByText(/An earlier count found files|leaves the list by itself|Last attempt to count/)).not.toBeInTheDocument()
  })

  it('says what a confirmation allows and warns of another installation', async () => {
    const waiting: LeftStorage = { ...disk, state: 'unconfirmed', error: 'not_confirmed' }
    show(waiting)
    fireEvent.click(await screen.findByRole('button', { name: confirm }))
    const dialog = screen.getByRole('alertdialog', { name: 'Is this storage yours?' })
    expect(dialog).toHaveTextContent('may then delete files in /mnt/old')
    expect(dialog).toHaveTextContent('Do not confirm a storage that another installation of Supermetry uses.')
    vi.mocked(confirmLeftStorage).mockResolvedValue(list(disk))
    fireEvent.click(within(dialog).getByRole('button', { name: confirm }))
    expect(await screen.findByText('Deletions work')).toBeVisible()
    expect(confirmLeftStorage).toHaveBeenCalledExactlyOnceWith(waiting)
  })

  it('gives a storage up only after its place was typed, and asks again when the number has changed', async () => {
    const away: LeftStorage = { ...disk, state: 'away', error: 'no_answer', pending_deletions: 2 }
    show(away)
    fireEvent.click(await screen.findByRole('button', { name: gone }))
    const dialog = screen.getByRole('alertdialog', { name: 'Give up this storage?' })
    expect(dialog).toHaveTextContent('deletes nothing in /mnt/old any more, also not the data of people who ask for deletion later. If the storage still exists, you have to delete that data there yourself.')
    expect(dialog).toHaveTextContent('If you add the storage again later, they are not made up for: delete those files yourself.')
    expect(dialog).toHaveTextContent('2 waiting deletions of expired recordings and uploads (source maps, debug files) are given up.')
    const giveUp = within(dialog).getByRole('button', { name: 'Give up this storage' })
    expect(giveUp).toBeDisabled()
    fireEvent.change(within(dialog).getByLabelText('Type /mnt/old to confirm'), { target: { value: '/mnt/ol' } })
    expect(giveUp).toBeDisabled()
    fireEvent.change(within(dialog).getByLabelText('Type /mnt/old to confirm'), { target: { value: '/mnt/old' } })

    vi.mocked(getLeftStorages).mockResolvedValue(list({ ...away, pending_deletions: 5 }))
    vi.mocked(removeLeftStorage).mockRejectedValueOnce(new ReplayApiError(409, 'changed', 'replay_left_deletions_changed')).mockResolvedValueOnce(list())
    fireEvent.click(giveUp)
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('5 deletions of expired recordings and uploads now wait for this storage. Check it, and then confirm again.')
    expect(dialog).toHaveTextContent('5 waiting deletions of expired recordings and uploads (source maps, debug files) are given up.')
    expect(removeLeftStorage).toHaveBeenCalledTimes(1)

    fireEvent.click(giveUp)
    await waitFor(() => expect(screen.queryByRole('heading', { name: 'Storages used before' })).not.toBeInTheDocument())
    expect(removeLeftStorage).toHaveBeenLastCalledWith({ ...away, pending_deletions: 5 })
  })

  const giveUp = async (away: LeftStorage) => {
    show(away)
    fireEvent.click(await screen.findByRole('button', { name: gone }))
    const dialog = screen.getByRole('alertdialog')
    fireEvent.change(within(dialog).getByLabelText('Type /mnt/old to confirm'), { target: { value: '/mnt/old' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Give up this storage' }))
  }
  const away: LeftStorage = { ...disk, state: 'away', error: 'no_answer' }

  it.each(['replay_left_changed', 'replay_left_deletions_changed'])('says why nothing happened when somebody else was faster: %s', async (code) => {
    vi.mocked(removeLeftStorage).mockImplementation(async () => {
      vi.mocked(getLeftStorages).mockResolvedValue(list())
      throw new ReplayApiError(409, 'changed', code)
    })
    await giveUp(away)
    await waitFor(() => expect(toast.error).toHaveBeenCalledExactlyOnceWith('changed'))
    expect(screen.queryByRole('heading', { name: 'Storages used before' })).not.toBeInTheDocument()
    expect(toast.success).not.toHaveBeenCalled()
  })

  it('looks at the list when the answer is lost: the storage can be off it', async () => {
    vi.mocked(removeLeftStorage).mockImplementation(async () => {
      vi.mocked(getLeftStorages).mockResolvedValue(list())
      throw new TypeError('Failed to fetch')
    })
    await giveUp(away)
    await waitFor(() => expect(toast.success).toHaveBeenCalledExactlyOnceWith('The storage is off the list.'))
    expect(toast.error).not.toHaveBeenCalled()
    expect(toast.info).not.toHaveBeenCalled()
  })

  it('says that the list was loaded again when the storage can no longer be taken off it', async () => {
    vi.mocked(removeLeftStorage).mockImplementation(async () => {
      vi.mocked(getLeftStorages).mockResolvedValue(list({ ...disk, state: 'ok', error: null }))
      throw new TypeError('Failed to fetch')
    })
    await giveUp(away)
    await waitFor(() => expect(toast.info).toHaveBeenCalledExactlyOnceWith('The answer of the server was lost. The list has been loaded again and shows the current state.'))
    expect(toast.success).not.toHaveBeenCalled()
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
  })

  it('says that the answer is lost while the storage is still on the list', async () => {
    vi.mocked(removeLeftStorage).mockRejectedValue(new TypeError('Failed to fetch'))
    await giveUp(away)
    expect(await screen.findByRole('alert')).toHaveTextContent('Failed to fetch')
    expect(getLeftStorages).toHaveBeenCalledTimes(2)
  })

  it.each([
    ['The files are really gone', confirmLeftStorageFilesGone, { state: 'ok', error: null, ...counted, kept_reason: 'files_vanished', vanished_kinds: ['replay'] }],
    ['Confirm this storage', confirmLeftStorage, { state: 'unconfirmed', error: 'not_confirmed' }],
  ] as const)('says that the list was loaded again when the answer is lost, and nothing if it cannot be loaded: %s', async (button, request, before) => {
    const storage = { ...disk, ...before } as LeftStorage
    for (const loads of [false, true]) {
      vi.mocked(request).mockImplementationOnce(async () => {
        if (loads) vi.mocked(getLeftStorages).mockResolvedValue(list({ ...disk, state: 'ok', error: null }))
        else vi.mocked(getLeftStorages).mockRejectedValue(new TypeError('Failed to fetch'))
        throw new TypeError('Failed to fetch')
      })
      if (!loads) {
        show(storage)
        fireEvent.click(await screen.findByRole('button', { name: button }))
      }
      const dialog = screen.getByRole('alertdialog')
      fireEvent.click(within(dialog).getByRole('button', { name: button }))
      if (loads) await waitFor(() => expect(dialog).not.toBeInTheDocument())
      else expect(await within(dialog).findByRole('alert')).toHaveTextContent('Failed to fetch')
      expect(toast.info).toHaveBeenCalledTimes(loads ? 1 : 0)
    }
    expect(toast.info).toHaveBeenCalledWith('The answer of the server was lost. The list has been loaded again and shows the current state.')
    expect(toast.success).not.toHaveBeenCalled()
    expect(toast.error).not.toHaveBeenCalled()
  })

  it('says that another installation goes on using its storage', async () => {
    show({ ...disk, state: 'unconfirmed', error: 'other_installation' })
    fireEvent.click(await screen.findByRole('button', { name: off }))
    const dialog = screen.getByRole('alertdialog', { name: 'Take this storage off the list?' })
    expect(dialog).toHaveTextContent('The other installation goes on using /mnt/old, and nothing is lost there.')
    expect(dialog).toHaveTextContent('also not the data of people who ask for deletion later')
    expect(within(dialog).getByRole('button', { name: 'Take off the list' })).toBeDisabled()
  })

  it('stores new keys and never shows the old ones', async () => {
    const away: LeftStorage = { ...s3, state: 'away', error: 'access_denied' }
    show(away)
    fireEvent.click(await screen.findByRole('button', { name: keys }))
    const dialog = screen.getByRole('dialog', { name: 'New keys for this storage' })
    expect(within(dialog).getByLabelText('Access key')).toHaveValue('')
    expect(within(dialog).getByLabelText('Secret key')).toHaveAttribute('type', 'password')
    fireEvent.change(within(dialog).getByLabelText('Access key'), { target: { value: 'id' } })
    fireEvent.change(within(dialog).getByLabelText('Secret key'), { target: { value: 'secret' } })
    vi.mocked(setLeftStorageKeys).mockRejectedValueOnce(new ReplayApiError(409, 'not accepted', 'replay_left_keys_refused')).mockResolvedValueOnce(list(s3))
    fireEvent.click(within(dialog).getByRole('button', { name: 'Save keys' }))
    expect(await within(dialog).findByText('not accepted')).toBeVisible()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Save keys' }))
    expect(await screen.findByText('Deletions work')).toBeVisible()
    expect(setLeftStorageKeys).toHaveBeenLastCalledWith(away, { access_key: 'id', secret_key: 'secret' })
  })

  it('adds a folder by hand after the account was confirmed', async () => {
    show()
    vi.stubGlobal('fetch', vi.fn(async () => new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } })))
    vi.mocked(addLeftStorage).mockRejectedValueOnce(new ReplayApiError(403, 'confirm', 'reauth_required')).mockResolvedValueOnce(list({ ...disk, state: 'unconfirmed', error: 'not_confirmed' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Add a storage used before' }))
    fireEvent.change(screen.getByLabelText('Folder'), { target: { value: '/mnt/old' } })
    fireEvent.click(screen.getByRole('button', { name: 'Add storage' }))
    fireEvent.change(await screen.findByLabelText('Password'), { target: { value: 'secret' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm' }))
    expect(await screen.findByText('Not confirmed')).toBeVisible()
    expect(addLeftStorage).toHaveBeenCalledTimes(2)
    expect(addLeftStorage).toHaveBeenLastCalledWith({ backend: 'disk', dir: '/mnt/old' })
  })

  it('adds a bucket with all its parts', async () => {
    show()
    vi.mocked(addLeftStorage).mockResolvedValue(list(s3))
    fireEvent.click(await screen.findByRole('button', { name: 'Add a storage used before' }))
    fireEvent.change(screen.getByLabelText('Kind of storage'), { target: { value: 's3' } })
    const values = { Endpoint: 'https://s3.test', Bucket: 'old', Region: 'eu', 'Prefix (optional)': '', 'Access key': 'id', 'Secret key': 'secret' }
    for (const [label, value] of Object.entries(values)) fireEvent.change(screen.getByLabelText(label), { target: { value } })
    fireEvent.click(screen.getByRole('button', { name: 'Add storage' }))
    await waitFor(() => expect(addLeftStorage).toHaveBeenCalledWith({ backend: 's3', s3: { endpoint: 'https://s3.test', bucket: 'old', region: 'eu', prefix: '', access_key: 'id', secret_key: 'secret' } }))
  })

  it('lists what the audit log knows, to add or to dismiss', async () => {
    vi.mocked(getLeftStorages).mockResolvedValue({ storages: [], earlier: [{ backend: 'disk', place: '/srv/first', left_at: '2026-09-01T10:00:00Z' }] })
    open()
    fireEvent.click(await screen.findByRole('button', { name: 'Add to the list' }))
    expect(screen.getByLabelText('Folder')).toHaveValue('/srv/first')
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    vi.mocked(dismissEarlierStorage).mockResolvedValue(list())
    fireEvent.click(await screen.findByRole('button', { name: 'Dismiss' }))
    fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Dismiss' }))
    await waitFor(() => expect(dismissEarlierStorage).toHaveBeenCalledWith('/srv/first'))
  })

  it('says when the list could not be loaded', async () => {
    vi.mocked(getLeftStorages).mockRejectedValueOnce(new ReplayApiError(500, 'broken')).mockResolvedValueOnce(list(disk))
    open()
    expect(await screen.findByRole('alert')).toHaveTextContent('The storages used before could not be loaded. broken')
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }))
    expect(await screen.findByText('Deletions work')).toBeVisible()
  })

  it('keeps an open dialog, and what was typed there, when a later load fails', async () => {
    const client = show({ ...s3, state: 'away', error: 'access_denied' })
    fireEvent.click(await screen.findByRole('button', { name: keys }))
    fireEvent.change(screen.getByLabelText('Secret key'), { target: { value: 'typed' } })
    vi.mocked(getLeftStorages).mockRejectedValue(new ReplayApiError(500, 'broken'))
    await act(() => client.refetchQueries())
    expect(getLeftStorages).toHaveBeenCalledTimes(2)
    expect(screen.getByLabelText('Secret key')).toHaveValue('typed')
    expect(screen.queryByText(/could not be loaded/)).not.toBeInTheDocument()
  })

  it('keeps the confirmation of the account when a later load fails', async () => {
    const client = show(away)
    fireEvent.click(await screen.findByRole('button', { name: gone }))
    fireEvent.change(screen.getByLabelText('Type /mnt/old to confirm'), { target: { value: '/mnt/old' } })
    vi.mocked(removeLeftStorage).mockRejectedValue(new ReplayApiError(403, 'confirm', 'reauth_required'))
    fireEvent.click(screen.getByRole('button', { name: 'Give up this storage' }))
    fireEvent.change(await screen.findByLabelText('Password'), { target: { value: 'typed' } })
    vi.mocked(getLeftStorages).mockRejectedValue(new ReplayApiError(500, 'broken'))
    await act(() => client.refetchQueries({ queryKey: ['replay'] }))
    expect(screen.getByLabelText('Password')).toHaveValue('typed')
  })

  it('shows nothing with a server that does not have the list', async () => {
    vi.mocked(getLeftStorages).mockRejectedValue(new ReplayApiError(404, 'not found'))
    open()
    await waitFor(() => expect(getLeftStorages).toHaveBeenCalledOnce())
    await act(async () => {})
    expect(document.body).toHaveTextContent(/^$/)
  })
})
