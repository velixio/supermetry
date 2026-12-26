import { cleanup, render } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

const browser = vi.hoisted(() => ({ zone: '' }))
vi.mock('@/lib/localTime', async (original) => ({ ...await original<typeof import('@/lib/localTime')>(), browserZone: () => browser.zone }))

import { OtherZone } from './TimesIn'

afterEach(cleanup)

const line = (project: string, zone: string) => {
  browser.zone = zone
  return render(<OtherZone timeZone={project} />).container.textContent
}

it.each([
  ['Asia/Kolkata', 'Asia/Calcutta'],
  ['Europe/Kyiv', 'Europe/Kiev'],
  ['Asia/Ho_Chi_Minh', 'Asia/Saigon'],
  ['Asia/Yangon', 'Asia/Rangoon'],
  ['Asia/Kathmandu', 'Asia/Katmandu'],
  ['UTC', 'Etc/UTC'],
])('says nothing for %s when the browser calls it %s', (project, zone) => {
  expect(line(project, zone)).toBe('')
  expect(line(zone, project)).toBe('')
})

it.each([
  ['Asia/Kolkata', 'Asia/Kathmandu'], // 15 minutes
  ['America/Denver', 'America/Phoenix'], // only in summer
  ['Europe/Kyiv', 'Asia/Jerusalem'], // only for a few days a year
  ['Europe/Istanbul', 'Europe/Kyiv'], // only since 2016
])('names %s when the browser has %s', (project, zone) => {
  expect(line(project, zone)).toBe(`Times in ${project}`)
})

it('takes a zone that the browser does not know for UTC', () => {
  expect(line('Mars/Olympus', 'UTC')).toBe('')
  expect(line('Mars/Olympus', 'Asia/Tokyo')).toBe('Times in UTC')
  expect(line('UTC', 'Mars/Olympus')).toBe('')
})
