import { expect, it, vi } from 'vitest'

const { post } = vi.hoisted(() => ({ post: vi.fn() }))
vi.mock('@/lib/api', () => ({ api: { POST: post } }))

import { heartbeatDemo } from './api'

it('sends the project organization even without an organization in the URL', async () => {
  post.mockResolvedValue({ response: new Response(null, { status: 204 }) })
  await heartbeatDemo(7, 3)
  expect(post).toHaveBeenCalledWith('/api/private/sites/{site}/demo/heartbeat', {
    params: { path: { site: 7 } },
    headers: { 'X-Supermetry-Org': '3' },
  })
})
