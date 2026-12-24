import { readFileSync } from 'node:fs'
import path from 'node:path'

import { describe, expect, it } from 'vitest'

import { ApiProblem } from '@/lib/apiProblem'

import { siteErrorField } from './SiteForm'

const codes = JSON.parse(readFileSync(path.resolve(process.cwd(), '../internal/problemcode/codes.json'), 'utf8')) as string[][]

describe('siteErrorField', () => {
  it('finds the field by the code of the server', () => {
    const fields = Object.fromEntries(
      codes.filter(([code]) => code.startsWith('site_') || code === 'currency_owner_only').map(([code]) => [code, siteErrorField(new ApiProblem(400, { code, detail: 'x' }))]),
    )
    expect(fields).toMatchObject({
      site_timezone_invalid: 'timezone',
      site_retention_invalid: 'retention',
      site_retention_limited: 'retention',
      site_currency_invalid: 'currency',
      site_currency_permanent: 'currency',
      currency_owner_only: 'currency',
      site_domain_invalid: 'domain',
    })
  })

  it('shows other errors at the domain', () => {
    for (const error of [new Error('unknown timezone'), { code: 'something_new' }, { code: 'toString' }, 'x', undefined]) {
      expect(siteErrorField(error)).toBe('domain')
    }
  })
})
