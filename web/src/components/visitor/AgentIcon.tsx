import { CircleHelpIcon } from 'lucide-react'
import { useId } from 'react'

import { shell } from '@/messages/shell'

export function AgentIcon({ value, icon, format }: { value?: string; icon: (value: string) => string; format?: (value: string) => string }) {
  const labelId = useId()
  const raw = value?.trim() ?? ''
  const src = icon(raw)
  const label = !raw || raw === 'Unknown' ? shell.unknown : format ? format(raw) : raw
  return (
    <span role="img" aria-labelledby={labelId} title={label} className="flex size-6 items-center justify-center">
      <span id={labelId} className="sr-only">{label}</span>
      {src.endsWith('/unknown.png') ? (
        <CircleHelpIcon aria-hidden="true" className="size-4 text-muted-foreground" />
      ) : (
        <img alt="" className="size-4 object-contain" loading="lazy" src={src} />
      )}
    </span>
  )
}
