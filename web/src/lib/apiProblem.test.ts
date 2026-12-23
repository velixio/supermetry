import { describe, expect, it } from 'vitest'

import { authProblemMessage } from '@/features/auth/api'
import { en } from '@/messages/en'

import { ApiProblem, readApiProblem, retryQuery } from './apiProblem'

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

describe('a query that took too long', () => {
  const answer = (type: string) => readApiProblem(new Response(JSON.stringify({ type, status: 503, detail: 'the query exceeded its execution time limit' }), { status: 503 }))

  it('says what to do, and is not asked again on its own', async () => {
    const problem = await answer('https://supermetry.com/problems/query-timeout')
    expect(problem.message).toBe('This took too long to load. Choose a shorter period or add a filter, or try again in a moment.')
    expect(retryQuery(0, problem)).toBe(false)
  })

  it('leaves other failures and their one retry alone', async () => {
    const problem = await answer('https://supermetry.com/problems/service-unavailable')
    expect(problem.message).toBe('the query exceeded its execution time limit')
    expect(retryQuery(0, problem)).toBe(true)
    expect(retryQuery(1, problem)).toBe(false)
    expect(retryQuery(0, new ApiProblem(500))).toBe(true)
  })
})

describe('a range before the raw data still kept', () => {
  it('names the first available date, also without the typed client', async () => {
    const problem = await readApiProblem(Response.json({ status: 400, detail: 'date range must start on 2026-10-01 or later', available_from: '2026-10-01' }, { status: 400 }))
    expect(problem.available_from).toBe('2026-10-01')
    expect(problem.message).toBe('Data for this view is available from Oct 1, 2026. Older raw data is no longer kept.')
  })
})
