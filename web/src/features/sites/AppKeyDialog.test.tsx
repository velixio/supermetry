import '@testing-library/jest-dom/vitest'

import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'

import { AppKeyDialog, PublicIngestKey } from './AppKeyDialog'

afterEach(cleanup)

describe('AppKeyDialog', () => {
  it('is wide, wraps long code lines and keeps the action buttons outside the scrolling body', () => {
    render(<AppKeyDialog appId="pub7" ingestKey="smk_x" onClose={() => undefined} />)
    const dialog = screen.getByRole('dialog')
    expect(dialog.className).toContain('sm:max-w-2xl')
    for (const name of ['Copy key', 'Copy snippet', 'Close']) expect(screen.getByRole('button', { name })).toBeInTheDocument()
    const pres = Array.from(dialog.querySelectorAll('pre'))
    expect(pres.length).toBeGreaterThan(0)
    for (const pre of pres) expect(pre.className).toMatch(/break-all|whitespace-pre-wrap/)
    const body = dialog.querySelector('[data-slot="app-key-body"]')
    expect(body?.className).toContain('overflow-y-auto')
    expect(body?.contains(screen.getByRole('button', { name: 'Copy key' }))).toBe(false)
  })
})

it('selects the full public key for keyboard copying in settings', () => {
  render(<PublicIngestKey value="smk_example" prefix="example" />)
  const field = screen.getByRole('textbox', { name: 'Ingest key' }) as HTMLTextAreaElement
  field.focus()
  expect(field.readOnly).toBe(true)
  expect(field.value.slice(field.selectionStart, field.selectionEnd)).toBe('smk_example')
})
