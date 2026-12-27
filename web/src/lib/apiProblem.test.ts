import { describe, expect, it } from 'vitest'

import { authProblemMessage } from '@/features/auth/api'
import { dataErrors } from '@/messages/dataErrors'
import { serverErrors } from '@/messages/serverErrors'

import { ApiProblem, readApiProblem, retryQuery } from './apiProblem'

const answer = (retryAfter: string, body: object) => readApiProblem(new Response(JSON.stringify(body), { status: 429, headers: { 'Retry-After': retryAfter } }))

describe('a locked second factor', () => {
  it.each([['810', '14 minutes'], ['60', '1 minute'], ['1', '1 minute']])('says how long to wait for Retry-After %s', async (seconds, wait) => {
    const problem = await answer(seconds, { code: 'second_factor_locked', detail: 'too many wrong codes' })
    expect(problem.message).toBe(`Too many wrong codes. Try again in ${wait}.`)
    expect(authProblemMessage(problem)).toBe(problem.message)
  })
})

describe('another limit', () => {
  it.each([['60', '1 minute'], ['600', '10 minutes']])('says how long to wait for Retry-After %s', async (seconds, wait) => {
    const problem = await answer(seconds, { code: 'rate_limited', detail: 'retry after the indicated delay' })
    expect(problem.message).toBe(`Too many attempts. Try again in ${wait}.`)
    expect(authProblemMessage(problem)).toBe(problem.message)
  })

  it.each(['', '0', '-5', '1', '59', 'Wed, 21 Oct 2026 07:28:00 GMT', '60, 60', '1e999'])('gives no time for Retry-After "%s", which is short or unusable', async (value) => {
    expect((await answer(value, { code: 'rate_limited', detail: 'retry after the indicated delay' })).message).toBe(serverErrors.rate_limited)
  })

  it('keeps a text that gives its own reason', async () => {
    expect((await answer('5', { detail: 'another import preview is already running' })).message).toBe('another import preview is already running')
  })
})

describe('a request that is refused only for now', () => {
  const text = async (status: number, body: BodyInit | null, retryAfter?: string) =>
    (await readApiProblem(new Response(body, { status, headers: retryAfter ? { 'Retry-After': retryAfter } : {} }), 'Could not be saved.')).message

  it.each([
    ['integration_rate_limited', '600', '10 minutes'], ['channel_test_rate_limited', '60', '1 minute'], ['repository_sync_too_soon', '60', '1 minute'],
    // No limit lasts longer than an hour, so a longer time comes from something else.
    ['rate_limited', '86400', '60 minutes'],
  ])('names the time of %s for Retry-After %s', async (code, retryAfter, wait) => {
    expect(await text(429, JSON.stringify({ code, detail: 'English' }), retryAfter)).toBe(`Too many attempts. Try again in ${wait}.`)
  })

  it.each(['import_preview_running', 'export_running'] as const)('keeps the reason of %s, which does not end by itself', async (code) => {
    expect(await text(429, JSON.stringify({ code, detail: 'English' }), '600')).toBe(serverErrors[code])
  })

  it('has a text for the answer of a proxy, which has no code', async () => {
    expect(await text(429, '<h1>Too Many Requests</h1>', '120')).toBe('Too many attempts. Try again in 2 minutes.')
    expect(await text(429, '<h1>Too Many Requests</h1>')).toBe(serverErrors.rate_limited)
    expect(await text(503, '<h1>Service Unavailable</h1>', '5')).toBe('Could not be saved.')
    expect((await readApiProblem(new Response('<h1>Service Unavailable</h1>', { status: 503 }))).message).toBe(serverErrors.server_busy)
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
    expect(problem.message).toBe('Details for this view are available from Oct 1, 2026. Older details are no longer kept.')
  })

  it('says that a goal was changed, when that is the reason', async () => {
    const problem = await readApiProblem(Response.json({ status: 400, code: 'goal_changed', params: { date: '2026-10-01' }, detail: 'the goal was added or changed', available_from: '2026-10-01' }, { status: 400 }))
    expect(problem.available_from).toBe('2026-10-01')
    expect(problem.message).toBe('This goal was added or changed after the details of older visits were removed. It has numbers only for periods that start on Oct 1, 2026 or later.')
  })
})

describe('a filter by a goal that the server cannot use', () => {
  const text = async (detail: string) => (await readApiProblem(new Response(JSON.stringify({ detail }), { status: 400 }))).message

  it.each([
    ['invalid filter "goal_id"', 'This goal no longer exists.'],
    ['invalid filter "goal_id": revenue metrics require an event goal', dataErrors.goalFilter.needsEvent],
    ['invalid filter "goal_id": custom event queries require an event goal', dataErrors.goalFilter.needsEvent],
    ['invalid filter "page"', 'invalid filter "page"'],
  ])('is said in the language of the dashboard: %s', async (detail, message) => {
    expect(await text(detail)).toBe(message)
  })
})
