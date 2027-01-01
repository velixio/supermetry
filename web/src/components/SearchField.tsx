import { SearchIcon } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'

import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'

type SearchFieldProps = {
  id?: string
  label: string
  placeholder: string
  value: string
  onSearch: (value: string) => void
}

export function SearchField({ id, label, placeholder, value, onSearch }: SearchFieldProps) {
  const [draft, setDraft] = useState(value)
  const edited = useRef(false)
  // Searches sent from here, until the last of them comes back as `value`.
  const sent = useRef<string[]>([])
  useEffect(() => {
    const at = sent.current.lastIndexOf(value)
    if (at >= 0 && at < sent.current.length - 1) {
      // An earlier search of ours: the last one normally follows at once. If not, show what applies.
      const timer = window.setTimeout(() => {
        if (edited.current) return
        sent.current = []
        setDraft(value)
      }, 1_000)
      return () => window.clearTimeout(timer)
    }
    sent.current = []
    if (at >= 0) return // our last search; what was typed since stays
    edited.current = false
    setDraft(value)
  }, [value])
  const search = (text: string) => {
    edited.current = false
    if (text !== value || sent.current.length > 0) sent.current.push(text)
    onSearch(text)
  }

  return (
    <form className="flex min-w-0 gap-1" onSubmit={(event) => { event.preventDefault(); setDraft(draft.trim()); search(draft.trim()) }}>
      <Input
        id={id}
        type="search"
        enterKeyHint="search"
        aria-label={id ? undefined : label}
        placeholder={placeholder}
        value={draft}
        onChange={(event) => {
          const next = event.target.value
          edited.current = true
          setDraft(next)
          if (!next && (value || sent.current.length > 0)) search('')
        }}
      />
      <Button type="submit" size="icon-sm" variant="outline" aria-label={label}><SearchIcon aria-hidden="true" /></Button>
    </form>
  )
}
