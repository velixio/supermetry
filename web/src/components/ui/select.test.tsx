import { cleanup, render } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from './select'

afterEach(cleanup)

const field = (value: string, options: string[], onValueChange: (value: string) => void) => (
  <form>
    <Select value={value} onValueChange={onValueChange}>
      <SelectTrigger aria-label="Field"><SelectValue /></SelectTrigger>
      <SelectContent>{options.map((option) => <SelectItem key={option} value={option}>{option}</SelectItem>)}</SelectContent>
    </Select>
  </form>
)

it.each([
  ['the first options arrive with the value', '', []],
  ['other options arrive with another value', 'sum', ['sum', 'rate']],
])('reports no choice when %s', (_, value, options) => {
  const onValueChange = vi.fn()
  const { rerender } = render(field(value, options, onValueChange))
  rerender(field('avg', ['avg', 'max'], onValueChange))
  expect(onValueChange).not.toHaveBeenCalledWith('')
})
