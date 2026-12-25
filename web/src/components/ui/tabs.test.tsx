import '@testing-library/jest-dom/vitest'

import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'

import { Tabs, TabsContent, TabsList, TabsTrigger } from './tabs'
import { tabsWithoutTheirPanel } from './tabsTestUtils'

afterEach(cleanup)

const page = (panels: string[]) => (
  <Tabs defaultValue="one">
    <TabsList><TabsTrigger value="one">One</TabsTrigger><TabsTrigger value="two">Two</TabsTrigger></TabsList>
    {panels.map((value) => <TabsContent key={value} value={value}>Panel {value}</TabsContent>)}
  </Tabs>
)

describe('Tabs', () => {
  it('names the panel of each tab, also of one that is not open', () => {
    render(page(['one', 'two']))
    for (const name of ['One', 'Two']) expect(screen.getByRole('tab', { name })).toHaveAttribute('aria-controls')
    expect(screen.getByRole('tabpanel', { name: 'One' }).id).toBe(screen.getByRole('tab', { name: 'One' }).getAttribute('aria-controls'))
    expect(tabsWithoutTheirPanel()).toEqual([])
  })

  it('names no panel that is not in the page, and follows when one comes or goes', () => {
    const { rerender } = render(page([]))
    for (const tab of screen.getAllByRole('tab')) expect(tab).not.toHaveAttribute('aria-controls')
    rerender(page(['two']))
    expect(screen.getByRole('tab', { name: 'One' })).not.toHaveAttribute('aria-controls')
    expect(screen.getByRole('tab', { name: 'Two' })).toHaveAttribute('aria-controls')
    expect(tabsWithoutTheirPanel()).toEqual([])
    rerender(page([]))
    expect(tabsWithoutTheirPanel()).toEqual([])
  })
})
