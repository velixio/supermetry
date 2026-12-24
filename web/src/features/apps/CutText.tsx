import { useState } from 'react'

/** Up to this length a text fits on a phone or wraps to a few lines. */
const FITS = 40

/** A long text (SQL, an address) in one line. It is a button that shows all of it: a tooltip needs a mouse. */
export function CutText({ text, className = '' }: { text: string; className?: string }) {
  const [open, setOpen] = useState(false)
  if (text.length <= FITS) return <span className={`block min-w-0 whitespace-normal wrap-anywhere ${className}`}>{text}</span>
  return (
    <button type="button" aria-expanded={open} onClick={() => setOpen(!open)}
      className={`block min-h-6 max-w-full min-w-0 text-start ${open ? 'whitespace-pre-wrap wrap-anywhere' : 'truncate'} ${className}`}>{text}</button>
  )
}
