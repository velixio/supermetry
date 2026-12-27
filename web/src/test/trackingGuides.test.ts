import { readFileSync } from 'node:fs'
import { expect, it } from 'vitest'

import { pagesSettingsTracking } from '@/messages/pagesSettingsTracking'

const guide = (name: string) => readFileSync(`../docs/guide/${name}.md`, 'utf8')

it('describes form events as attempts and explains how to count confirmed submissions', () => {
  expect(pagesSettingsTracking.tracker.controls.forms.help).toMatch(/attempts to submit a form/i)
  for (const name of ['migrate-from-plausible', 'migrate-from-umami']) {
    expect(guide(name)).toMatch(/Form: Submit.*attempt.*confirms success/)
  }
})

it('explains where the optional ASN lookup appears', () => {
  expect(guide('configuration')).toMatch(/GeoLite2-ASN.*diagnostics.*network organization.*bot traffic/)
  expect(guide('configuration')).not.toContain('with ASN data, the network')
})
