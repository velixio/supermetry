import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { ReplaySettingsForm } from './ReplaySettingsForm'

afterEach(cleanup)
beforeEach(() => {
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
})

describe('ReplaySettingsForm', () => {
  it('disables locked fields and explains that the environment controls them', () => {
    render(
      <ReplaySettingsForm
        settings={{
          enabled: true,
          mask: { value: true, configured: false, locked: true },
          sample_rate: { value: 15, locked: false },
          retention_days: { value: 30, locked: false },
          quota_bytes: { value: 5_000_000_000, locked: false },
          triggers: { error: true, rage_click: true, url: false, manual: true, url_patterns: ['/checkout/*'] },
          consent: 'auto',
        }}
        saving={false}
        onSave={vi.fn()}
      />,
    )

    expect(screen.getByRole('switch', { name: 'Mask page content' })).toBeDisabled()
    expect(screen.getByText('Masking is required by the instance.')).toBeVisible()
    expect(screen.getByText('Configured masking: off. Effective masking: on.')).toBeVisible()
  })

  const settings = (enabled: boolean) => ({
    enabled,
    mask: { value: false, locked: false },
    sample_rate: { value: 15, locked: false },
    retention_days: { value: 30, locked: false },
    quota_bytes: { value: 5_000_000_000, locked: false },
    triggers: { error: true, rage_click: true, url: true, manual: true, url_patterns: [] },
    consent: 'auto' as const,
  })

  it('requires instance permission before a project can enable replay', () => {
    const onSave = vi.fn()
    render(<ReplaySettingsForm settings={{ ...settings(false), configured_enabled: false, instance_enabled: false, restrictions: ['instance_replay_disabled'] }} saving={false} onSave={onSave} />)
    expect(screen.getByRole('switch', { name: 'Enable session replay for this project' })).toBeDisabled()
    expect(screen.getByText(/Instance replay is off/)).toBeVisible()
  })

  it('lets a permitted project explicitly opt in and sends that choice', () => {
    const onSave = vi.fn()
    render(<ReplaySettingsForm settings={{ ...settings(false), configured_enabled: false, instance_enabled: true }} saving={false} onSave={onSave} />)
    fireEvent.click(screen.getByRole('switch', { name: 'Enable session replay for this project' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save replay settings' }))
    expect(onSave).toHaveBeenCalledWith(expect.objectContaining({ configured_enabled: true }))
  })

  it('allows tighter values under an instance cap and shows configured versus effective values', () => {
    const onSave = vi.fn()
    render(<ReplaySettingsForm settings={{ ...settings(true), configured_enabled: true, instance_enabled: true, sample_rate: { value: 10, configured: 40, locked: true, maximum: 10, restriction: 'instance_sample_rate_cap' } }} saving={false} onSave={onSave} />)
    expect(screen.getByRole('spinbutton', { name: 'Sample rate (%)' })).toBeEnabled()
    expect(screen.getByRole('spinbutton', { name: 'Sample rate (%)' })).toHaveAttribute('max', '10')
    expect(screen.getByText('Configured: 40. Effective: 10.')).toBeVisible()
    fireEvent.change(screen.getByRole('spinbutton', { name: 'Sample rate (%)' }), { target: { value: '11' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save replay settings' }))
    expect(onSave).not.toHaveBeenCalled()
    fireEvent.change(screen.getByRole('spinbutton', { name: 'Sample rate (%)' }), { target: { value: '5' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save replay settings' }))
    expect(onSave).toHaveBeenCalledWith(expect.objectContaining({ sample_rate: expect.objectContaining({ value: 5 }) }))
  })

  it('shows the organization retention cap and limits the retention input to it', () => {
    render(<ReplaySettingsForm settings={{ ...settings(true), configured_enabled: true, instance_enabled: true, restrictions: ['org_retention_capped'], retention_days: { value: 30, configured: 90, locked: false, maximum: 30, restriction: 'org_retention_capped' } }} saving={false} onSave={vi.fn()} />)
    expect(screen.getByRole('spinbutton', { name: 'Retention (days)' })).toHaveAttribute('max', '30')
    expect(screen.getByText('Configured: 90. Effective: 30.')).toBeVisible()
    expect(screen.getByText(/Organization maximum: 30 days, set by your plan/)).toBeVisible()
    expect(screen.queryByText(/Instance maximum/)).toBeNull()
  })

  it('keeps the instance wording when the instance cap is the limit', () => {
    render(<ReplaySettingsForm settings={{ ...settings(true), configured_enabled: true, instance_enabled: true, retention_days: { value: 20, configured: 90, locked: true, maximum: 20, restriction: 'instance_retention_days_cap' } }} saving={false} onSave={vi.fn()} />)
    expect(screen.getByText(/Instance maximum: 20/)).toBeVisible()
    expect(screen.queryByText(/Organization maximum/)).toBeNull()
  })

  it('allows withdrawing a stored project opt-in after instance replay is disabled', () => {
    const onSave = vi.fn()
    render(<ReplaySettingsForm settings={{ ...settings(false), configured_enabled: true, instance_enabled: false }} saving={false} onSave={onSave} />)
    fireEvent.click(screen.getByRole('switch', { name: 'Enable session replay for this project' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save replay settings' }))
    expect(onSave).toHaveBeenCalledWith(expect.objectContaining({ configured_enabled: false }))
    expect(screen.getByRole('switch', { name: 'Enable session replay for this project' })).toBeDisabled()
  })

  it('says that nothing is recorded when consent is set to never', () => {
    render(<ReplaySettingsForm settings={{ ...settings(false), configured_enabled: true, instance_enabled: true, consent: 'never', restrictions: ['project_consent_never'] }} saving={false} onSave={vi.fn()} />)
    expect(screen.getByText('Off')).toBeVisible()
    expect(screen.getByText('Consent is set to "Never record", so nothing is recorded.')).toBeVisible()
  })

  it('says that nothing is recorded with a sample rate of 0', () => {
    render(<ReplaySettingsForm settings={{ ...settings(false), configured_enabled: true, instance_enabled: true, sample_rate: { value: 0, locked: false }, restrictions: ['sample_rate_zero'] }} saving={false} onSave={vi.fn()} />)
    expect(screen.getByText('Off')).toBeVisible()
    expect(screen.getByText('The sample rate is 0%, so nothing is recorded.')).toBeVisible()
  })

  it('disables inactive triggers without rewriting stored settings', () => {
    const onSave = vi.fn()
    const stored = { ...settings(true), configured_enabled: true, instance_enabled: true }
    render(<ReplaySettingsForm settings={stored} saving={false} onSave={onSave} />)
    for (const name of ['JavaScript errors', 'Rage clicks', 'Matching URLs', 'Manual trigger']) {
      expect(screen.getByRole('switch', { name })).toBeDisabled()
      fireEvent.click(screen.getByRole('switch', { name }))
    }
    expect(screen.getByRole('textbox', { name: 'URL patterns' })).toBeDisabled()
    expect(screen.getByText(/Triggered capture is unavailable under the sampling ceiling/)).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'Save replay settings' }))
    expect(onSave).toHaveBeenCalledWith(expect.objectContaining({ triggers: stored.triggers }))
  })

  it('keeps settings read-only without edit permission', () => {
    render(<ReplaySettingsForm settings={{ ...settings(true), configured_enabled: true, instance_enabled: true }} editable={false} saving={false} onSave={vi.fn()} />)
    for (const control of screen.getAllByRole('switch')) expect(control).toBeDisabled()
    expect(screen.queryByRole('button', { name: 'Save replay settings' })).not.toBeInTheDocument()
  })

  it('asks for the quota in GiB and keeps the exact bytes until it is changed', () => {
    const onSave = vi.fn()
    render(<ReplaySettingsForm settings={{ ...settings(true), configured_enabled: true, instance_enabled: true, quota_bytes: { value: 5_000_000_000, locked: false, maximum: 5_000_000_000 } }} saving={false} onSave={onSave} />)
    const quota = screen.getByRole('spinbutton', { name: 'Quota (GiB)' })
    expect(quota).toHaveValue(4.65)
    expect(screen.getByText(/Instance maximum: 4\.7 GiB/)).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'Save replay settings' }))
    expect(onSave).toHaveBeenLastCalledWith(expect.objectContaining({ quota_bytes: expect.objectContaining({ value: 5_000_000_000 }) }))
    fireEvent.change(quota, { target: { value: '2.5' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save replay settings' }))
    expect(onSave).toHaveBeenLastCalledWith(expect.objectContaining({ quota_bytes: expect.objectContaining({ value: 2.5 * 1024 ** 3 }) }))
  })
})
