import { createHash } from 'node:crypto'

import '@testing-library/jest-dom/vitest'
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'

import { encodeQrMatrix, TotpQr } from './TotpQr'

const setupUrl = (email: string) =>
  `otpauth://totp/Supermetry:${email}?algorithm=SHA1&digits=6&issuer=Supermetry&period=30&secret=${'JBSWY3DPEHPK3PXP'.repeat(2)}`

describe('encodeQrMatrix', () => {
  // The hashes are from the npm package qrcode 1.5.4 (byte mode, level L, mask 0).
  it.each([
    [134, 41, '6c17fb42427c8e4a'],
    [135, 45, 'c83a1f150cbaeddc'],
    [230, 53, '10fe871d1c57b85f'],
    [231, 57, '1ce36e65c4373389'],
    [400, 69, '1cb3c3f0e9ac034e'],
    [858, 97, '35252fac5cb9aab6'],
  ])('draws %i characters like another encoder', (length, size, hash) => {
    const matrix = encodeQrMatrix('a'.repeat(length))
    const modules = matrix.map((row) => row.map((dark) => (dark ? '1' : '0')).join('')).join('')
    expect(matrix).toHaveLength(size)
    expect(createHash('sha256').update(modules).digest('hex').slice(0, 16)).toBe(hash)
  })

  it('refuses a text that no supported size holds', () => {
    expect(() => encodeQrMatrix('a'.repeat(859))).toThrow('too long')
  })
})

describe('TotpQr', () => {
  afterEach(() => cleanup())

  it.each(['a@b.co', 'owner@supermetry.test', `${'a'.repeat(242)}@example.com`])('shows a code for %s', (email) => {
    render(<TotpQr uri={setupUrl(email)} />)
    expect(screen.getByRole('img')).toBeVisible()
  })

  it('says so instead of failing when the address is too long', () => {
    render(<TotpQr uri={setupUrl('a'.repeat(900))} />)
    expect(screen.getByRole('status')).toHaveTextContent('Enter the setup key below')
  })
})
