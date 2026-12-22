import { describe, expect, it } from 'vitest'

import { authProblemMessage } from '@/features/auth/api'
import { en } from '@/messages/en'

import { readApiProblem } from './apiProblem'

const answer = (retryAfter: string, body: object) => readApiProblem(new Response(JSON.stringify(body), { status: 429, headers: { 'Retry-After': retryAfter } }))

describe('a locked second factor', () => {
  it.each([['810', '14 minutes'], ['60', '1 minute'], ['1', '1 minute']])('says how long to wait for Retry-After %s', async (seconds, wait) => {
    const problem = await answer(seconds, { code: 'second_factor_locked', detail: 'too many wrong codes' })
    expect(problem.message).toBe(`Too many wrong codes. Try again in ${wait}.`)
    expect(authProblemMessage(problem)).toBe(problem.message)
  })

  it('keeps the message of other limits', async () => {
    const problem = await answer('60', { detail: 'retry after the indicated delay' })
    expect(problem.message).toBe('retry after the indicated delay')
    expect(authProblemMessage(problem)).toBe(en.auth.rateLimited)
  })
})
