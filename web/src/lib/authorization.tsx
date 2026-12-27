import { createContext, useContext, type ReactNode } from 'react'
import { interpolate } from '@/lib/i18n'
import { shell } from '@/messages/shell'

export type Capability =
  'profiles.read' | 'replay.read' | 'data.export' | 'billing.manage'
export type Authorization = { replay_visible?: boolean; effective_capabilities?: readonly string[]; role?: string }

// The server computes role defaults and additive grants. Missing policy data denies
// access; the UI must never recreate role policy or grant itself a fallback.
export function hasCapability(
  membership: Authorization | undefined,
  capability: Capability,
): boolean {
  if (capability === 'replay.read' && membership?.replay_visible === false) return false
  return membership?.effective_capabilities?.includes(capability) === true
}

const AuthorizationContext = createContext<Authorization | undefined>(undefined)

export function AuthorizationProvider({
  membership,
  children,
}: {
  membership?: Authorization
  children: ReactNode
}) {
  return (
    <AuthorizationContext.Provider value={membership}>
      {children}
    </AuthorizationContext.Provider>
  )
}

export function useCapability(capability: Capability): boolean {
  return hasCapability(useContext(AuthorizationContext), capability)
}

/** Whether the person may set up a project: make its keys and change its settings. */
export function useCanManage(): boolean {
  const role = useContext(AuthorizationContext)?.role
  return role === 'owner' || role === 'admin'
}

export function AccessDenied({ subject }: { subject: string }) {
  return (
    <p role="alert" className="text-sm text-muted-foreground">
      {interpolate(shell.accessDenied, { subject })}
    </p>
  )
}
