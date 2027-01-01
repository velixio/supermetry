import { SearchIcon } from 'lucide-react'
import { useEffect, useState } from 'react'

import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'

type SearchFieldProps = {
  id?: string
  label: string
  placeholder: string
  /** From the address (`useLocation`), which changes at once. `useSearch` follows later and would undo what was typed since. */
  value: string
  onSearch: (value: string) => void
}

export function SearchField({ id, label, placeholder, value, onSearch }: SearchFieldProps) {
  const [draft, setDraft] = useState(value)
  useEffect(() => setDraft(value), [value])

  return (
    <form className="flex min-w-0 gap-1" onSubmit={(event) => { event.preventDefault(); setDraft(draft.trim()); onSearch(draft.trim()) }}>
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
          if (!next && value) onSearch('')
        }}
      />
      <Button type="submit" size="icon-sm" variant="outline" aria-label={label}><SearchIcon aria-hidden="true" /></Button>
    </form>
  )
}
