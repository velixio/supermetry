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
  // Our own search comes back as `value` a moment later; it must not replace what was typed since.
  const sent = useRef(value)
  useEffect(() => {
    if (value !== sent.current) setDraft(value)
    sent.current = value
  }, [value])
  const search = (next: string) => {
    sent.current = next
    onSearch(next)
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
          setDraft(next)
          if (!next && value) search('')
        }}
      />
      <Button type="submit" size="icon-sm" variant="outline" aria-label={label}><SearchIcon aria-hidden="true" /></Button>
    </form>
  )
}
