import '@testing-library/jest-dom/vitest'
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, expect, it } from 'vitest'

import { CohortStart, lastDay, useCohortStart } from './cohortStart'

function Answer({ day }: { day?: string }) {
  useCohortStart(day)
  return null
}
const page = (...days: (string | undefined)[]) => <CohortStart line={(day) => <p>{`from ${day}`}</p>}>{days.map((day, index) => <Answer day={day} key={index} />)}</CohortStart>

afterEach(cleanup)

it('shows one line with the last day, and follows the answers', () => {
  const { rerender } = render(page('2026-10-03', undefined, '2026-10-05'))
  expect(screen.getByText('from 2026-10-05')).toBeVisible()
  rerender(page('2026-10-03', undefined, undefined))
  expect(screen.getByText('from 2026-10-03')).toBeVisible()
  rerender(page())
  expect(screen.queryByText(/^from/)).not.toBeInTheDocument()
})

it('does nothing outside of a page that collects the days', () => {
  expect(render(<Answer day="2026-10-03" />).container).toBeEmptyDOMElement()
  expect(lastDay([undefined])).toBeUndefined()
})
