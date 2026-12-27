import '@testing-library/jest-dom/vitest'

import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import type { AdminSystem } from './adminApi'

let system: Partial<AdminSystem>
vi.mock('./adminApi', async (original) => ({
  ...await original<typeof import('./adminApi')>(),
  useAdminSystem: () => ({ data: system, isPending: false, error: null }),
}))

import { AdminSystemPage } from './AdminSystemPage'

const older: Partial<AdminSystem> = {
  generated_at: '2026-12-25T10:00:00Z', version: '0.2.0', schema_version: 353, latest_schema_version: 353, uptime_seconds: 60,
  database: { size_bytes: 1024, connections: 3, max_connections: 100 }, data_dir: null, replay_dir: null,
  ingest: { queue_depth: 0, drops_503: 0, accepted_total: 5 }, jobs: [], smtp_configured: true,
  update: { current_version: '0.2.0', latest_version: null, update_available: false, checked_at: null, check_error: null },
}

describe('AdminSystemPage', () => {
  afterEach(cleanup)

  it('leaves the stored names out when the server does not send them', () => {
    system = older
    render(<AdminSystemPage />)
    expect(screen.getByRole('region', { name: 'Database' })).toBeVisible()
    expect(screen.queryByRole('region', { name: 'Stored names' })).toBeNull()
  })

  it('does not call a development build up to date in the system summary', () => {
    system = { ...older, version: 'dev', update: { ...older.update!, current_version: 'dev' } }
    render(<AdminSystemPage />)
    expect(screen.queryByText('Up to date')).not.toBeInTheDocument()
    expect(screen.getByRole('status')).toHaveTextContent('This build cannot be compared with the latest release.')
  })

  it('shows the stored names', () => {
    system = { ...older, stored_names: [{ kind: 'city', fill: 0.5 }] }
    render(<AdminSystemPage />)
    expect(screen.getByRole('region', { name: 'Stored names' })).toHaveTextContent('City50%')
  })
})
