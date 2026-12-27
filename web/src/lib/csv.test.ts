import createClient from 'openapi-fetch'
import { afterEach, describe, expect, it, vi } from 'vitest'

const { post, get } = vi.hoisted(() => ({ post: vi.fn(), get: vi.fn() }))
vi.mock('./api', () => ({ api: { POST: post, GET: get } }))
import { csvRows, downloadStatsCSV } from './csv'

const query = { siteId: 1, dateRange: { from: '2026-10-01', to: '2026-10-02' }, dimensions: ['page'], metrics: ['visitors' as const], filters: [] }
afterEach(() => { vi.restoreAllMocks(); vi.unstubAllGlobals() })

describe('CSV coverage labels', () => {
  it('preserves the server verified-only filename for the downloaded CSV', async () => {
    const names: string[] = []
    vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) { names.push(this.download) })
    Object.defineProperty(URL, 'createObjectURL', { configurable: true, value: vi.fn(() => 'blob:test') })
    Object.defineProperty(URL, 'revokeObjectURL', { configurable: true, value: vi.fn() })
    post.mockResolvedValue({ data: 'page,visitors\n/public,1', response: new Response(null, { headers: { 'Content-Disposition': 'attachment; filename="site-query-verified-only.csv"', 'X-Supermetry-Privacy-Scope': 'verified-only' } }) })
    await downloadStatsCSV(query)
    expect(names).toEqual(['site-query-verified-only.csv'])
  })

  it('preserves genuine authorization failures rather than downloading an empty file', async () => {
    const error = { status: 403, detail: 'Policy restricted' }
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => undefined)
    post.mockResolvedValue({ error, response: new Response(null, { status: 403 }) })
    await expect(downloadStatsCSV(query)).rejects.toMatchObject(error)
    expect(click).not.toHaveBeenCalled()
  })

  it('reports a download that breaks off and saves no file', async () => {
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => undefined)
    const createObjectURL = vi.fn(() => 'blob:test')
    Object.defineProperty(URL, 'createObjectURL', { configurable: true, value: createObjectURL })
    const body = new ReadableStream({
      start(controller) { controller.enqueue(new TextEncoder().encode('page,visitors\n/public,1\n')) },
      pull(controller) { controller.error(new TypeError('network error')) },
    })
    const client = createClient({ baseUrl: 'https://analytics.example', fetch: async () => new Response(body, { headers: { 'Content-Type': 'text/csv' } }) })
    post.mockImplementation(client.POST)
    await expect(downloadStatsCSV(query)).rejects.toThrow('network error')
    expect(createObjectURL).not.toHaveBeenCalled()
    expect(click).not.toHaveBeenCalled()
  })

  it('says when the file reaches the row limit of the server', async () => {
    vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => undefined)
    Object.defineProperty(URL, 'createObjectURL', { configurable: true, value: vi.fn(() => 'blob:test') })
    Object.defineProperty(URL, 'revokeObjectURL', { configurable: true, value: vi.fn() })
    const answer = (rows: number, headers: Record<string, string>) => ({ data: `page,visitors\r\n${'/public,1\r\n'.repeat(rows)}`, response: new Response(null, { headers }) })
    for (const [rows, headers, want] of [
      [2, { 'X-Supermetry-Row-Limit': '3' }, undefined],
      [3, { 'X-Supermetry-Row-Limit': '3' }, 3],
      [3, {}, undefined],
    ] as const) {
      post.mockResolvedValue(answer(rows, { ...headers }))
      expect(await downloadStatsCSV(query)).toBe(want)
    }
  })

  it.each([
    ['', 0],
    ['page\r\n', 0],
    ['page\r\n/a\r\n/b', 2],
    ['page\r\n"/a\r\nsecond ""line"""\r\n/b\r\n', 2],
  ])('counts the rows of %j', (text, want) => {
    expect(csvRows(text)).toBe(want)
  })
})

it('falls back to days like the chart when the selected hours expired', async () => {
  get.mockResolvedValueOnce({ error: { available_from: '2026-11-01' }, response: new Response(null, { status: 400 }) })
    .mockResolvedValueOnce({ data: 'time,visitors,previous_year_visitors', response: new Response() })
  vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => undefined)
  await downloadStatsCSV({ ...query, dimensions: ['time'], interval: 'hour', compare: 'previous_year' })
  expect(get.mock.calls.slice(-2).map(([, options]) => options.params.query.interval)).toEqual(['hour', 'day'])
})

it('downloads calendar comparisons from the time series with the selected interval', async () => {
  get.mockResolvedValue({ data: 'time,visitors,previous_year_visitors', response: new Response() })
  vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => undefined)
  await downloadStatsCSV({ ...query, dimensions: ['time'], interval: 'week', compare: 'previous_year', includeImported: false })
  expect(get).toHaveBeenCalledWith('/api/private/stats/timeseries', expect.objectContaining({
    params: { query: expect.objectContaining({ interval: 'week', compare: 'previous_year', include_imported: false, format: 'csv', limit: 'all' }) },
  }))
})
