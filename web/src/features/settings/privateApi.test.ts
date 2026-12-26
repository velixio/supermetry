import { QueryClient } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'
import { createSessionLifecycle } from '@/lib/session-lifecycle'
import { api } from '@/lib/api'
import { disableTOTP, downloadSiteExport, enrollTOTP, privateRequest, regenerateTOTPRecoveryCodes, uploadSiteImport } from './privateApi'

const { sessionKnown } = vi.hoisted(() => ({ sessionKnown: vi.fn<() => Promise<boolean> | undefined>() }))
vi.mock('@/lib/session-lifecycle', async (original) => ({ ...await original<typeof import('@/lib/session-lifecycle')>(), sessionKnown }))
vi.mock('@/lib/api', () => ({ api: { GET: vi.fn(), POST: vi.fn(), DELETE: vi.fn() } }))

class UploadRequest extends EventTarget {
  static latest: UploadRequest
  upload = new EventTarget()
  status = 201
  responseText = '{"id":12}'
  open = vi.fn()
  setRequestHeader = vi.fn()
  send = vi.fn()
  abort = vi.fn(() => this.dispatchEvent(new Event('abort')))
  constructor() { super(); UploadRequest.latest = this }
}
afterEach(() => vi.unstubAllGlobals())
function setup() {
  vi.stubGlobal('XMLHttpRequest', UploadRequest)
  const session = createSessionLifecycle({ client: new QueryClient(), fetch: vi.fn().mockResolvedValue(new Response(null, { status: 204 })), origin: window.location.origin, cookie: () => '', replace: vi.fn(), broadcast: vi.fn() })
  const progress = vi.fn()
  const start = () => uploadSiteImport(1, 2, 'umami', new File(['fixture'], 'import.zip'), progress, session.registerPrivateTask)
  return { session, progress, start }
}
it.each(['logout', 'switch', 'login'])('aborts uploads on %s and discards late progress/load', async (change) => {
  const { session, progress, start } = setup()
  const result = start()
  const rejected = expect(result).rejects.toMatchObject({ name: 'AbortError' })
  const request = UploadRequest.latest
  request.upload.dispatchEvent(new ProgressEvent('progress', { lengthComputable: true, loaded: 1, total: 2 }))
  expect(progress).toHaveBeenCalledExactlyOnceWith(50)
  if (change === 'logout') await session.requestLogout()
  else if (change === 'switch') session.sessionChanged()
  else session.resetAfterLogin()
  await rejected
  expect(request.abort).toHaveBeenCalledOnce()
  request.upload.dispatchEvent(new ProgressEvent('progress', { lengthComputable: true, loaded: 2, total: 2 }))
  request.dispatchEvent(new Event('load'))
  expect(progress).toHaveBeenCalledTimes(1)
})
it('unregisters completed uploads and keeps organization and CSRF headers', async () => {
  const { session, start } = setup()
  document.cookie = 'supermetry_csrf=upload-token'
  const result = start()
  const request = UploadRequest.latest
  expect(request.setRequestHeader).toHaveBeenCalledWith('X-Supermetry-Org', '2')
  expect(request.setRequestHeader).toHaveBeenCalledWith('X-CSRF-Token', 'upload-token')
  request.dispatchEvent(new Event('load'))
  await expect(result).resolves.toEqual({ id: 12 })
  session.resetAfterLogin()
  expect(request.abort).not.toHaveBeenCalled()
})
it('waits while the page asks who signed in, and then sends the new token', async () => {
  const { start } = setup()
  document.cookie = 'supermetry_csrf=old-token'
  let answer!: (stays: boolean) => void
  sessionKnown.mockReturnValueOnce(new Promise((resolve) => { answer = resolve }))
  const result = start()
  const request = UploadRequest.latest
  expect(request.open).not.toHaveBeenCalled()
  document.cookie = 'supermetry_csrf=new-token'
  answer(true)
  await vi.waitFor(() => expect(request.send).toHaveBeenCalledOnce())
  expect(request.setRequestHeader).toHaveBeenCalledWith('X-CSRF-Token', 'new-token')
  request.dispatchEvent(new Event('load'))
  await expect(result).resolves.toEqual({ id: 12 })
})
it('sends nothing when somebody else signed in', async () => {
  const { session, start } = setup()
  sessionKnown.mockReturnValueOnce(Promise.resolve(false))
  const result = expect(start()).rejects.toMatchObject({ name: 'AbortError' })
  session.sessionChanged()
  await result
  expect(UploadRequest.latest.send).not.toHaveBeenCalled()
})
it('unregisters failed uploads and prevents uploads after logout starts', async () => {
  const { session, start } = setup()
  const result = start()
  const request = UploadRequest.latest
  request.dispatchEvent(new Event('error'))
  await expect(result).rejects.toThrow('Upload failed')
  await session.requestLogout()
  expect(request.abort).not.toHaveBeenCalled()
  await expect(start()).rejects.toMatchObject({ name: 'AbortError' })
  expect(UploadRequest.latest.send).not.toHaveBeenCalled()
})

it('says how long to wait when an upload is refused, and does not send it again', async () => {
  const { start } = setup()
  const result = start()
  const request = Object.assign(UploadRequest.latest, { status: 429, responseText: '{"code":"rate_limited","detail":"retry after the indicated delay"}', getResponseHeader: (name: string) => (name === 'Retry-After' ? '300' : null) })
  request.dispatchEvent(new Event('load'))
  await expect(result).rejects.toThrow('Too many attempts. Try again in 5 minutes.')
  expect(request.send).toHaveBeenCalledTimes(1)
  expect(UploadRequest.latest).toBe(request)
})

it('sends TOTP reauthentication only in request bodies', async () => {
  const post = vi.mocked(api.POST)
  const remove = vi.mocked(api.DELETE)
  post.mockResolvedValue({ data: { url: 'otpauth://totp/test', recovery_codes: ['one'] }, error: undefined, response: new Response(null, { status: 201 }) } as never)
  remove.mockResolvedValue({ data: undefined, error: undefined, response: new Response(null, { status: 204 }) } as never)
  const body = { current_password: 'pw-123456789', code: '123456' }

  await enrollTOTP(body)
  await regenerateTOTPRecoveryCodes(body)
  await disableTOTP(body)

  expect(post).toHaveBeenNthCalledWith(1, '/api/private/me/totp', { body, params: undefined })
  expect(post).toHaveBeenNthCalledWith(2, '/api/private/me/totp/recovery-codes', { body, params: undefined })
  expect(remove).toHaveBeenCalledWith('/api/private/me/totp', { body, params: undefined })
})

it('passes the abort signal on, so that a left page stops its query', async () => {
  vi.mocked(api.GET).mockResolvedValue({ data: { ok: true }, response: new Response(null, { status: 200 }) } as never)
  const { signal } = new AbortController()
  await privateRequest('GET', '/api/private/sites/7/app/overview', { signal })
  expect(vi.mocked(api.GET).mock.calls[0]?.[1]).toMatchObject({ signal })
})

it.each([
  ['{"detail":"other exports are running; try again in a few minutes"}', 'other exports are running; try again in a few minutes'],
  ['<html>', 'Export failed (503)'],
])('names the reason when an export is refused', async (body, message) => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(body, { status: 503 })))
  await expect(downloadSiteExport(7, 3, '2026-10-01', '2026-10-02')).rejects.toThrow(message)
})
