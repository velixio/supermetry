import { describe, expect, it } from 'vitest'

import { switchLocale } from '@/lib/i18n'
import { formatDay, safeGitHubUrl, timeInZone } from './format'

it('keeps calendar days fixed and converts instants to the project zone in the selected language', async () => {
  await switchLocale('de')
  try {
    expect(formatDay('2026-12-26')).toBe('26. Dez. 2026')
    expect(timeInZone('2026-12-26T22:00:00Z', 'Asia/Kathmandu')).toBe('27.12.2026, 03:45:00')
  } finally {
    await switchLocale('en')
  }
})

describe('safeGitHubUrl', () => {
  it('accepts https github.com links only', () => {
    expect(safeGitHubUrl('https://github.com/o/r/issues/1')).toBe('https://github.com/o/r/issues/1')
    for (const bad of [
      'javascript:alert(1)', 'http://github.com/o/r/issues/1', 'https://github.com.evil.com/o/r/issues/1',
      'https://evil.com/github.com/o/r/issues/1', 'https://user\u0040github.com/o/r/issues/1', 'data:text/html,x', 'not a url', '', null, undefined,
    ]) expect(safeGitHubUrl(bad)).toBeNull()
  })
})
