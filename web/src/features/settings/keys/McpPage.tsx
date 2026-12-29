import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { uiSettings } from '@/messages/uiSettings'

import { KeysManager } from './ApiKeysPage'
import { McpClientConfig } from './McpClientConfig'

export function McpPage({ orgId, role, sites }: { orgId: number; role: string; sites: { id: number; name: string }[] }) {
  if (role === 'owner' || role === 'admin') {
    return <KeysManager orgId={orgId} sites={sites} createRequested={false} initialPurpose="mcp" mcpOnly />
  }
  const t = uiSettings.mcp
  return (
    <PageContainer className="max-w-[1200px]">
      <PageHeader title={t.title} description={t.description} />
      <McpClientConfig />
    </PageContainer>
  )
}
