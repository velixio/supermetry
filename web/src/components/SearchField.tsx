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
  const input = useRef<HTMLInputElement>(null)
  const edited = useRef(false)
  const sent = useRef(value)
  // The field follows the address. A search that comes back late must not replace what is being typed.
  useEffect(() => {
    sent.current = value
    if (edited.current && document.activeElement === input.current) return
    edited.current = false
    setDraft(value)
  }, [value])
  const search = (text: string) => {
    edited.current = false
    sent.current = text
    onSearch(text)
  }

  return (
    <form className="flex min-w-0 gap-1" onSubmit={(event) => { event.preventDefault(); setDraft(draft.trim()); search(draft.trim()) }}>
      <Input
        ref={input}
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
          if (!next && (value || sent.current)) search('')
        }}
      />
      <Button type="submit" size="icon-sm" variant="outline" aria-label={label}><SearchIcon aria-hidden="true" /></Button>
    </form>
  )
}
