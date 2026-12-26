import { afterAll, describe, expect, it } from 'vitest'

import { switchLocale } from '@/lib/i18n'

import { describeRule, type RuleTrigger } from './ruleTypes'

const text = (trigger: RuleTrigger) => describeRule({ trigger, filters: {}, actions: [] })
const issue: RuleTrigger = { type: 'issue', issue: { on: ['new', 'escalated'] } }
const users: RuleTrigger = { type: 'event', event: { measure: 'users', above: 5, window_minutes: 60 } }
const below: RuleTrigger = { type: 'metric', metric: { name: 'crash_free_users', op: 'below', critical: 99, window_minutes: 60 } }
const monitor: RuleTrigger = { type: 'monitor', monitor: { slugs: ['nightly'], on: ['missed', 'timeout'] } }

describe('describeRule', () => {
  afterAll(() => switchLocale('en'))

  it('writes the values of a rule in words', () => {
    expect(text(issue)).toBe('Issue new, escalated')
    expect(text(users)).toBe('Issue with more than 5 affected users in 60 min')
    expect(text({ type: 'event', event: { above: 5, window_minutes: 60 } })).toBe('Issue with more than 5 events in 60 min')
    expect(text(below)).toBe('Crash-free users (%) below 99')
    expect(text(monitor)).toBe('Cron monitor nightly: Missed, Timed out')
  })

  it('writes them in the chosen language', async () => {
    await switchLocale('de')
    expect(text(issue)).toBe('Problem neu, eskaliert')
    expect(text(users)).toBe('Problem mit mehr als 5 betroffenen Nutzern in 60 Min.')
    expect(text(below)).toMatch(/ unter 99$/)
    expect(text(monitor)).toBe('Cron-Monitor nightly: Verpasst, Zeitüberschreitung')
  })
})
