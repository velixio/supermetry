import { deviceIcon } from '@/lib/agent-icons'
import { shellFilters } from '@/messages/shellFilters'

import { AgentLabel } from './AgentLabel'

export function deviceName(value: string): string {
  const names: Record<string, string> = shellFilters.screenSizes
  return names[value.toLowerCase()] ?? value.charAt(0).toUpperCase() + value.slice(1)
}

export function DeviceLabel({ value }: { value?: string | null }) {
  return <AgentLabel format={deviceName} icon={deviceIcon(value ?? '')} value={value} />
}
