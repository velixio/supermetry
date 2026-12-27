import '@testing-library/jest-dom/vitest'
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'

import { SourceIcon } from './TopList'

afterEach(cleanup)

describe('SourceIcon', () => {
  it('matches source names and hosts to distinct local paths', () => {
    const { rerender } = render(<SourceIcon value="" />)
    const paths = new Set<string>()
    for (const [name, host] of [
      ['GitHub', ' WWW.GITHUB.COM '],
      ['Hacker News', 'news.ycombinator.com'],
      ['X/Twitter', 't.co'],
      ['Google', 'google.com'],
      ['Facebook', 'lm.facebook.com'],
      ['YouTube', 'youtu.be'],
      ['Perplexity', 'perplexity.ai'],
      ['Product Hunt', 'producthunt.com'],
      ['Reddit', 'reddit.com'],
    ]) {
      rerender(<SourceIcon value={name} />)
      const icon = screen.getByTestId('source-icon')
      expect(icon).toHaveAttribute('aria-hidden', 'true')
      expect(icon).toHaveAttribute('viewBox', '0 0 24 24')
      const path = icon.querySelector('path')!.getAttribute('d')!
      expect(path).toBeTruthy()
      expect(paths.has(path)).toBe(false)
      paths.add(path)
      rerender(<SourceIcon value={host} />)
      expect(screen.getByTestId('source-icon').querySelector('path')).toHaveAttribute('d', path)
    }
  })

  it.each(['', '(direct)'])('uses the compass for "%s"', (value) => {
    render(<SourceIcon value={value} />)
    expect(screen.getByTestId('source-icon')).toHaveClass('lucide-compass')
  })

  it.each(['newsletter', 'Email', 'e-mail'])('uses mail for %s', (value) => {
    render(<SourceIcon value={value} />)
    expect(screen.getByTestId('source-icon')).toHaveClass('lucide-mail')
  })

  it.each([
    ['LinkedIn', 'L'], ['Bing', 'B'], ['Slack', 'S'], ['ChatGPT', 'C'],
    ['notgithub.com', 'N'], ['github.com.example.org', 'G'], ['email.example', 'E'],
    ['gemini.google.com', 'G'], ['#42', '4'], ['…東京', '東'],
  ])('shows a decorative initial for %s', (value, initial) => {
    render(<SourceIcon value={value} />)
    const icon = screen.getByTestId('source-icon')
    expect(icon).toHaveAttribute('aria-hidden', 'true')
    expect(icon).toHaveTextContent(initial)
  })
})
