import { useEffect, useRef, useState } from 'react'
import { Button } from '@/components/ui/button'
import { uiSettings } from '@/messages/uiSettings'
import { mcpEndpoint } from './presets'

const protocolVersion = '2025-06-18'

async function checkServer(key: string, site: number, signal: AbortSignal) {
  async function rpc(id: number | undefined, method: string, params: object) {
    const response = await fetch(mcpEndpoint(), {
      method: 'POST', credentials: 'omit', mode: 'same-origin', redirect: 'error', cache: 'no-store', signal,
      headers: { 'Content-Type': 'application/json', Accept: 'application/json, text/event-stream', Authorization: 'Bearer ' + key, 'MCP-Protocol-Version': protocolVersion },
      body: JSON.stringify({ jsonrpc: '2.0', id, method, params }),
    })
    if (!response.ok) throw new Error('HTTP ' + response.status)
    if (id === undefined && response.status === 202) return
    const message = await response.json()
    if (message.jsonrpc !== '2.0' || message.id !== id || message.error || !message.result || message.result.isError) throw new Error(method)
    return message.result
  }
  const server = await rpc(1, 'initialize', { protocolVersion, capabilities: {}, clientInfo: { name: 'Supermetry', version: '1' } })
  if (server.protocolVersion !== protocolVersion || !server.capabilities?.tools) throw new Error('initialize')
  await rpc(undefined, 'notifications/initialized', {})
  const { tools } = await rpc(2, 'tools/list', {})
  if (!Array.isArray(tools) || !['get_connection_info', 'get_site_context'].every(name => tools.some(tool => tool.name === name))) throw new Error('tools/list')
  const { structuredContent: info } = await rpc(3, 'tools/call', { name: 'get_connection_info', arguments: {} })
  if (info?.status !== 'connected' || !info.mcp_only || !info.read_only || info.site_access !== 'selected') throw new Error('get_connection_info')
  const { structuredContent: context } = await rpc(4, 'tools/call', { name: 'get_site_context', arguments: { site } })
  if (context?.site !== site || !context.last_complete_day || typeof context.timezone !== 'string' || !context.timezone) throw new Error('get_site_context')
  const available = (name: string) => tools.some(tool => tool.name === name)
  const sample = context.kind === 'app' ? 'get_app_overview' : 'get_summary'
  if (!available(sample)) {
    // A logs-only key should never read raw logs as a setup side effect.
    if (context.kind === 'app') return context.timezone + (available('search_logs') ? ' · mcp:logs' : ' · get_site_context')
    throw new Error(sample)
  }
  const { structuredContent: data } = await rpc(5, 'tools/call', { name: sample, arguments: { site, date_from: context.last_complete_day, date_to: context.last_complete_day } })
  if (sample === 'get_summary') {
    if (data?.report?.site !== site || data.report.timezone !== context.timezone || data.report.date_to !== context.last_complete_day) throw new Error(sample)
  } else if (typeof data?.events !== 'number') {
    throw new Error(sample)
  }
  return context.timezone + ' · ' + sample
}

export function TestMcp({ apiKey, site }: { apiKey: string; site: number }) {
  const t = uiSettings.exports.form
  const [busy, setBusy] = useState(false)
  const [result, setResult] = useState('')
  const active = useRef<AbortController | null>(null)
  useEffect(() => () => active.current?.abort(), [])
  async function test() {
    const controller = new AbortController()
    active.current = controller
    const timer = setTimeout(() => controller.abort(), 15000)
    setBusy(true)
    setResult('')
    try {
      const zone = await checkServer(apiKey, site, controller.signal)
      setResult('MCP · ' + t.testOk + ' · #' + site + ' · ' + zone)
    } catch (error) {
      const reason = error instanceof Error && /^(HTTP [0-9]{3}|initialize|tools\/(list|call)|get_connection_info|get_site_context|get_summary|get_app_overview)$/.test(error.message) ? ' · ' + error.message : ''
      setResult(t.testFailed + reason)
    } finally {
      clearTimeout(timer)
      setBusy(false)
    }
  }
  return <div className="flex flex-wrap items-center gap-2">
    <Button type="button" variant="outline" onClick={() => void test()} disabled={busy}>{busy ? t.testing : t.test}</Button>
    <span role="status" className="text-sm text-muted-foreground">{result}</span>
  </div>
}
