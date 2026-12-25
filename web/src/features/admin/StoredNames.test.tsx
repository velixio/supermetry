import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'

import type { AdminSystem } from './adminApi'
import { StoredNames } from './StoredNames'

type Names = AdminSystem['stored_names']

const kinds: Names[number]['kind'][] = ['path', 'referrer', 'source', 'medium', 'campaign', 'utm_content', 'utm_term', 'event_name', 'browser', 'os', 'region', 'city', 'browser_version', 'os_version', 'language', 'hostname']

const names = (fills: Partial<Record<Names[number]['kind'], number>>): Names => kinds.map((kind) => ({ kind, fill: fills[kind] ?? 0 }))

const rows = () => screen.queryAllByRole('listitem').map((row) => row.textContent)

afterEach(cleanup)

describe('StoredNames', () => {
  it('shows the five fullest kinds first, and the others on request', () => {
    render(<StoredNames names={names({ city: 0.5, path: 1, source: 0.996, browser: 0.8, os: 0.004, region: 0.799 })} />)

    expect(rows()).toEqual([
      'Page100%Full: new names are counted as "Other"',
      'Source99%Nearly full',
      'Browser80%Nearly full',
      'Region79%',
      'City50%',
    ])
    expect(screen.getByRole('progressbar', { name: 'Source' })).toHaveAttribute('aria-valuetext', '99%')

    const button = screen.getByRole('button', { name: 'Show all', expanded: false })
    fireEvent.click(button)
    expect(rows()).toHaveLength(16)
    expect(rows()[5]).toBe('Operating systemunder 1%')
    expect(rows()[6]).toBe('Referrer0%')
    fireEvent.click(screen.getByRole('button', { name: 'Hide', expanded: true }))
    expect(rows()).toHaveLength(5)
  })

  it('has one line while every kind is nearly empty', () => {
    render(<StoredNames names={names({ city: 0.0099, path: 0.001 })} />)

    expect(screen.getByText('All kinds have plenty of room.')).toBeVisible()
    expect(rows()).toEqual([])
    fireEvent.click(screen.getByRole('button', { name: 'Show all' }))
    expect(within(screen.getAllByRole('listitem')[0]!).getByText('City')).toBeVisible()
    expect(rows()).toHaveLength(16)
  })

  it.each([[0.29, '29%', '29'], [0.57, '57%', '57'], [0.996, '99%', '99'], [0.99999, '99%', '99'], [1, '100%', '100']])('shows %s as %s', (fill, text, now) => {
    render(<StoredNames names={names({ city: fill })} />)

    const bar = screen.getByRole('progressbar', { name: 'City' })
    expect(bar).toHaveAttribute('aria-valuetext', text)
    expect(bar).toHaveAttribute('aria-valuenow', now)
  })

  it('has the button before the list, where it stays when the list grows', () => {
    render(<StoredNames names={names({ city: 0.5 })} />)

    expect(screen.getByRole('button').compareDocumentPosition(screen.getByRole('list'))).toBe(Node.DOCUMENT_POSITION_FOLLOWING)
  })

  it('shows the kinds as soon as one reaches 1%', () => {
    render(<StoredNames names={names({ city: 0.01 })} />)

    expect(screen.queryByText('All kinds have plenty of room.')).toBeNull()
    expect(rows()[0]).toBe('City1%')
  })
})
