import { useState } from 'react'
import { shell } from '@/messages/shell'

type AgentLabelProps = {
  icon: string
  value?: string | null
  format?: (value: string) => string
}

export function AgentLabel({ icon, value, format }: AgentLabelProps) {
  const [failedIcon, setFailedIcon] = useState<string>()
  // 'Unknown' is also what the API sends for an unrecognised agent; both cases show the translated word.
  const raw = value?.trim()
  const name = raw && raw !== 'Unknown' ? raw : undefined

  return (
    <span className="flex items-center gap-2 whitespace-nowrap">
      {failedIcon !== icon ? (
        <img
          alt=""
          aria-hidden="true"
          className="size-4 shrink-0 object-contain"
          decoding="async"
          height={16}
          loading="lazy"
          src={icon}
          width={16}
          onError={() => setFailedIcon(icon)}
        />
      ) : null}
      <span>{name === undefined ? shell.unknown : format ? format(name) : name}</span>
    </span>
  )
}
