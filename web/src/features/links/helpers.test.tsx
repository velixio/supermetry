import '@testing-library/jest-dom/vitest'
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'

import { buildInput, expirySkipped, toLocalInput } from './LinkDialog'
import LinkQr, { qrSvg } from './LinkQr'
import type { ShortLink } from './types'

const form = {
  name: ' N ', slug: ' ', destination: ' https://a.example ', utm_source: ' s ', utm_medium: '', utm_campaign: '', utm_term: '', utm_content: '',
  enabled: false, expires: '', clickLimit: ' ',
}

describe('buildInput', () => {
  it('trims values, omits an empty slug on create and clears optional limits', () => {
    expect(buildInput(form, null, 'UTC')).toEqual({
      name: 'N', destination: 'https://a.example', utm_source: 's', utm_medium: '', utm_campaign: '', utm_term: '', utm_content: '',
      enabled: false, expires_at: null, click_limit: null,
    })
  })

  it('sends the slug on edit only when it changed', () => {
    const existing = { slug: 'keep' } as ShortLink
    expect(buildInput({ ...form, slug: 'keep' }, existing, 'UTC')).not.toHaveProperty('slug')
    expect(buildInput({ ...form, slug: 'moved' }, existing, 'UTC')).toHaveProperty('slug', 'moved')
  })

  it('takes an expiry through the input as the time in the zone of the project', () => {
    const iso = '2030-05-06T19:08:00.000Z'
    expect(toLocalInput(iso, 'Asia/Kolkata')).toBe('2030-05-07T00:38')
    expect(buildInput({ ...form, expires: '2030-05-07T00:38' }, null, 'Asia/Kolkata')).toHaveProperty('expires_at', iso)
    expect(toLocalInput(null, 'UTC')).toBe('')
    expect(toLocalInput('garbage', 'UTC')).toBe('')
  })
})

describe('the expiry around a change of the clocks', () => {
  // 01:30 comes twice on this night in New York; the input cannot say which one it is, nor the seconds.
  const existing = { slug: 'keep', expires_at: '2030-11-03T06:30:45Z' } as ShortLink
  const zone = 'America/New_York'

  it('is sent on edit only when the field was changed', () => {
    const shown = toLocalInput(existing.expires_at, zone)
    expect(shown).toBe('2030-11-03T01:30')
    expect(buildInput({ ...form, expires: shown }, existing, zone)).not.toHaveProperty('expires_at')
    expect(buildInput({ ...form, expires: '2030-11-04T01:30' }, existing, zone)).toHaveProperty('expires_at', '2030-11-04T06:30:00.000Z')
    expect(buildInput({ ...form, expires: '' }, existing, zone)).toHaveProperty('expires_at', null)
  })

  it('knows a time that the clocks skip', () => {
    expect(expirySkipped('2030-03-10T02:30', zone)).toBe(true)
    expect(expirySkipped('2030-03-10T03:00', zone)).toBe(false)
    expect(expirySkipped('2030-11-03T01:30', zone)).toBe(false)
    expect(expirySkipped('2030-03-10T02:30', 'UTC')).toBe(false)
    expect(expirySkipped('', zone)).toBe(false)
  })
})

describe('LinkQr', () => {
  afterEach(() => cleanup())

  it('draws a quiet zone around a square module grid', () => {
    const svg = qrSvg([[true, false], [false, true]])
    expect(svg).toContain('viewBox="0 0 10 10"')
    expect(svg).toContain('M4 4h1v1h-1z')
    expect(svg).toContain('M5 5h1v1h-1z')
  })

  it('explains when the URL is too long to encode locally', () => {
    render(<LinkQr name="x" url={`https://supermetry.com/${'a'.repeat(900)}`} />)
    expect(screen.getByRole('status')).toHaveTextContent('too long')
  })
})
