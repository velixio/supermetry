import '@testing-library/jest-dom/vitest'

import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'

import { DeployList, deployMarkers } from './DeployMarkers'
import { dayInZone, formatDeltaPp } from './format'

const deploy = (id: number, at: string, release = '1.1.0') => ({ id, release, environment: 'production', name: '', url: '', at })

describe('deploy markers', () => {
  afterEach(cleanup)

  it('keeps one marker per deploy inside the plotted days and drops the rest', () => {
    const days = ['2026-11-14', '2026-11-15', '2026-11-16']
    const markers = deployMarkers([deploy(1, '2026-11-15T10:00:00Z'), deploy(2, '2026-11-01T10:00:00Z', '1.0.0'), deploy(3, '2026-11-16T09:00:00Z', '1.2.0')], 'UTC', days)
    expect(markers.map((m) => [m.key, m.day, m.label])).toEqual([[1, '2026-11-15', '1.1.0'], [3, '2026-11-16', '1.2.0']])
  })

  it('labels a deploy with its version, towards the middle of the chart', () => {
    const days = ['2026-11-14', '2026-11-15', '2026-11-16', '2026-11-17']
    const markers = deployMarkers([deploy(1, '2026-11-14T10:00:00Z', 'com.example.shop@12.4.0'), deploy(2, '2026-11-17T10:00:00Z', 'com.example.shop@12.4.0+c0ffee12c0ffee12')], 'UTC', days)
    expect(markers.map((m) => [m.label, m.early])).toEqual([['12.4.0', true], ['12.4.0+c0f…', false]])
    expect(markers[1]!.title).toContain('com.example.shop@12.4.0+c0ffee12c0ffee12')
  })

  it('keeps the version of a name without a package', () => {
    const label = (release: string) => deployMarkers([deploy(1, '2026-11-15T10:00:00Z', release)], 'UTC', ['2026-11-15'])[0]!.label
    expect(['My Shop App 1.2.3 (45)', 'shop-frontend-v2.0.1', 'c0ffee12c0ffee12', 'nightly', 'My Python 3.11 app 1.2.3', 'Shop (1.2.3)', 'shop@2026-11-20.1', '2026-11-20.1'].map(label))
      .toEqual(['1.2.3', 'v2.0.1', 'c0ffee12c0…', 'nightly', '1.2.3', '1.2.3', '2026-11-20…', '2026-11-20…'])
  })

  it('finds the version next to a build number, a system or a date', () => {
    const labels = {
      'App 1.2.3 (4.5)': '1.2.3', 'App 1.2.3 (1.2.3.45)': '1.2.3', 'App 1.2.3 [4.5]': '1.2.3', 'Shop [1.2.3]': '1.2.3',
      'Shop 1.2.3 for iOS 17.0': '1.2.3', 'shop@release-1.2.3': '1.2.3', 'web-20261120-1.4.0': '1.4.0',
      'shop@12.4.0-rc.1': '12.4.0-rc.1', 'shop@2026-11-20': '2026-11-20', 'shop@nightly': 'nightly', 'shop@': 'shop@',
    }
    const label = (release: string) => deployMarkers([deploy(1, '2026-11-15T10:00:00Z', release)], 'UTC', ['2026-11-15'])[0]!.label
    expect(Object.fromEntries(Object.keys(labels).map((release) => [release, label(release)]))).toEqual(labels)
  })

  it('places a deploy on the local day of the site time zone', () => {
    expect(dayInZone('2026-11-15T20:00:00Z', 'Asia/Kolkata')).toBe('2026-11-16')
    const markers = deployMarkers([deploy(1, '2026-11-15T20:00:00Z')], 'Asia/Kolkata', ['2026-11-15'])
    expect(markers).toEqual([])
  })

  it('lists deploys as text and renders nothing for none', () => {
    const { container, rerender } = render(<DeployList deploys={[deploy(1, '2026-11-15T10:00:00Z')]} timezone="UTC" />)
    expect(screen.getByRole('list', { name: 'Deploys' })).toHaveTextContent('1.1.0 Nov 15, 2026 · production')
    rerender(<DeployList deploys={[]} timezone="UTC" />)
    expect(container).toBeEmptyDOMElement()
  })

  it('formats signed percentage-point deltas', () => {
    expect(formatDeltaPp(-0.03)).toBe('−3.0 pp')
    expect(formatDeltaPp(0.0125)).toBe('+1.3 pp')
    expect(formatDeltaPp(0)).toBe('0.0 pp')
    expect(formatDeltaPp(null)).toBe('n/a')
  })
})
