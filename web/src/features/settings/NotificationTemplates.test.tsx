import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

const save = vi.fn()
const reset = vi.fn()
const saveSettings = vi.fn()
const templateData = { data: [
  { kind: 'email', subject: 'Alert', body: 'Site {{.site_id}}', is_default: false }, { kind: 'slack', body: '', is_default: true },
], settings: { history_retention_days: 30 }, variables: ['site_id', 'value'] }
vi.mock('./notificationTemplatesApi', () => ({
  useNotificationTemplates: () => ({ data: templateData, error: null }),
  useSaveNotificationTemplate: () => ({ mutate: save, isPending: false, error: null }),
  useResetNotificationTemplate: () => ({ mutateAsync: reset, isPending: false, error: null }),
  useSaveNotificationSettings: () => ({ mutate: saveSettings, isPending: false, error: null }),
  previewNotificationTemplate: (_org: number, _kind: string, input: { body: string }) =>
    Promise.resolve(input.body ? { subject: 'Alert', body: 'Site 7' } : { body: 'Error count in Test project' }),
}))

import { NotificationTemplates } from './NotificationTemplates'

describe('NotificationTemplates', () => {
  afterEach(cleanup)
  it('documents variables, previews, saves and resets', async () => {
    render(<NotificationTemplates orgId={3} canManage />)
    expect(await screen.findByText('Site 7')).toBeVisible()
    expect(screen.getByText('{{.site_id}}')).toBeVisible()
    fireEvent.change(screen.getByLabelText('Message'), { target: { value: 'Value {{.value}}' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save template' }))
    expect(save).toHaveBeenCalledWith({ kind: 'email', input: { subject: 'Alert', body: 'Value {{.value}}' } })
    fireEvent.click(screen.getByRole('button', { name: 'Reset to default' }))
    expect(screen.getByRole('alertdialog', { name: 'Reset the template for Email?' })).toBeVisible()
    expect(reset).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Reset template' }))
    await waitFor(() => expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument())
    expect(reset).toHaveBeenCalledExactlyOnceWith('email')
    fireEvent.change(screen.getByLabelText('Keep delivery history'), { target: { value: '90' } })
    await waitFor(() => expect(saveSettings).toHaveBeenCalledWith({ history_retention_days: 90 }))
  })

  it('shows the standard text when there is no template', async () => {
    render(<NotificationTemplates orgId={3} canManage />)
    expect(screen.queryByText(/each alert sends its own text/)).toBeNull()
    fireEvent.change(screen.getByLabelText('Template channel'), { target: { value: 'slack' } })
    expect(await screen.findByText('Error count in Test project')).toBeVisible()
    expect(screen.getByLabelText('Message')).toHaveValue('')
    expect(screen.getByLabelText('Message')).toHaveAccessibleDescription(/each alert sends its own text/)
    expect(screen.getByRole('button', { name: 'Save template' })).toBeDisabled()
    // Nothing is saved, so there is nothing to ask: only the draft goes.
    fireEvent.change(screen.getByLabelText('Message'), { target: { value: 'Draft' } })
    fireEvent.click(screen.getByRole('button', { name: 'Reset to default' }))
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
    expect(screen.getByLabelText('Message')).toHaveValue('')
  })
})
