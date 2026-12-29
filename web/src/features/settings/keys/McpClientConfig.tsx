import { pagesSettings } from '@/messages/pagesSettings'
import { useId, useState } from 'react'

import { SegmentedControl } from '@/components/SegmentedControl'
import { uiSettings } from '@/messages/uiSettings'

import { CopyBlock } from './CopyBlock'
import { mcpConfig, type McpClient } from './presets'
import { TestMcp } from './TestMcp'

export function McpClientConfig({ apiKey, site }: { apiKey?: string; site?: number }) {
  const t = uiSettings.mcp
  const [client, setClient] = useState<McpClient>('claude')
  const panelId = useId()
  const labels = { claude: 'Claude Code', cursor: t.clients.cursor, codex: 'Codex', vscode: 'VS Code', generic: t.clients.generic }
  const files = { claude: '.mcp.json', cursor: '.cursor/mcp.json', codex: '~/.codex/config.toml', vscode: '.vscode/mcp.json', generic: t.intro.generic }
  const options = (Object.keys(labels) as McpClient[]).map((value) => ({ value, label: labels[value] }))
  return (
    <div className="flex min-w-0 flex-col items-start gap-3">
      <SegmentedControl wrap aria-label={t.clientLabel} value={client} onValueChange={setClient} options={options} panelId={panelId} />
      <div id={panelId} role="tabpanel" className="flex w-full min-w-0 flex-col gap-2">
        <p className="text-sm text-muted-foreground"><code>{files[client]}</code></p>
        <CopyBlock key={client} value={mcpConfig(client)} what={pagesSettings.keys.clientConfiguration(labels[client])} />
        <p className="text-sm text-muted-foreground">{client === 'generic' ? <><code>{'<key>'}</code> = {uiSettings.wizard.secretLabel}</> : <><code dir="ltr">{'SUPERMETRY_MCP_KEY'}</code> = {uiSettings.wizard.secretLabel}</>}</p>
      </div>
      {apiKey && site ? <TestMcp apiKey={apiKey} site={site} /> : null}
    </div>
  )
}
