import { render, type RenderOptions } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { useState, type ReactNode } from 'react'
import { AuthorizationProvider } from '@/lib/authorization'
import { renderWithRouter } from './renderWithRouter'

export const testCapabilities = [
  'profiles.read',
  'replay.read',
  'data.export',
  'billing.manage',
]

export function Authorized({ children }: { children: ReactNode }) {
  const [client] = useState(() => new QueryClient({ defaultOptions: { queries: { retry: false } } }))
  return (
    <QueryClientProvider client={client}>
      <AuthorizationProvider
        membership={{ effective_capabilities: testCapabilities }}
      >
        {children}
      </AuthorizationProvider>
    </QueryClientProvider>
  )
}

// Existing feature tests explicitly model an authorized user. Security tests use
// AuthorizationProvider directly with the exact server-granted capabilities.
export function renderAuthorized(
  children: ReactNode,
  options?: Omit<RenderOptions, 'wrapper'>,
) {
  return render(children, { ...options, wrapper: Authorized })
}

export function renderAuthorizedWithRouter(
  children: ReactNode,
  initialEntry = '/',
) {
  return renderWithRouter(<Authorized>{children}</Authorized>, initialEntry)
}
