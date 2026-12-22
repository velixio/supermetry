import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { RevealPanel } from './github-stars/StarsRepos'
import type { Pixel } from './pixels/api'
import { PixelList } from './pixels/PixelList'
import { pixelSnippets } from './pixels/snippets'

const pixel: Pixel = { id: 1, public_id: 'pAAAAAAAAAAA', name: 'GitHub profile', badge_label: 'views', enabled: true, created_at: '2026-10-01T00:00:00Z', total: 1234, views_30d: 56, gif_url: 'https://sm.example/px/pAAAAAAAAAAA.gif', svg_url: 'https://sm.example/px/pAAAAAAAAAAA.svg' }

// Servers without HTTPS have no Clipboard API, only the copy command and its event.
describe('copy buttons on plain http', () => {
  let clipboard = ''
  beforeEach(() => {
    clipboard = 'old content'
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: undefined })
    Object.defineProperty(document, 'execCommand', { configurable: true, value: () => {
      const event = Object.assign(new Event('copy', { bubbles: true, cancelable: true }), {
        clipboardData: { setData: (_type: string, value: string) => { clipboard = value } },
      })
      document.body.dispatchEvent(event)
      return true
    } })
  })
  afterEach(() => {
    cleanup()
    Reflect.deleteProperty(navigator, 'clipboard')
    Reflect.deleteProperty(document, 'execCommand')
  })

  it('copies the webhook secret that is shown once, and says so', async () => {
    render(<RevealPanel reveal={{ repo: 'owner/name', webhook_url: 'https://sm.example/hook', webhook_secret: 'secret-value' }} onDismiss={vi.fn()} />)
    fireEvent.click(screen.getAllByRole('button', { name: /^Copy/ })[1]!)
    expect(await screen.findByText('Copied')).toBeInTheDocument()
    expect(clipboard).toBe('secret-value')
  })

  it('does not say "Copied" when the browser refuses', async () => {
    Object.defineProperty(document, 'execCommand', { configurable: true, value: () => false })
    render(<RevealPanel reveal={{ repo: 'owner/name', webhook_url: 'https://sm.example/hook', webhook_secret: 'secret-value' }} onDismiss={vi.fn()} />)
    fireEvent.click(screen.getAllByRole('button', { name: /^Copy/ })[1]!)
    await new Promise((resolve) => setTimeout(resolve, 20))
    expect(screen.queryByText('Copied')).not.toBeInTheDocument()
  })

  it('copies a pixel snippet from the menu', async () => {
    render(
      <QueryClientProvider client={new QueryClient()}>
        <PixelList siteId={7} pixels={[pixel]} homepage="https://example.com" />
      </QueryClientProvider>,
    )
    fireEvent.keyDown(screen.getByRole('button', { name: /copy/i }), { key: 'Enter' })
    fireEvent.click((await screen.findAllByRole('menuitem')).at(-1)!)
    await vi.waitFor(() => expect(clipboard).toBe(pixelSnippets(pixel, 'https://example.com').html))
  })
})
