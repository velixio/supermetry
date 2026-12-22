import http from 'node:http'
import type { AddressInfo } from 'node:net'

export const streamPath = '/api/private/realtime/stream'

/** A reverse proxy in front of the test server that can cut, delay and refuse the live stream. */
export async function streamProxy(target: string) {
  const { hostname, port, host } = new URL(target)
  const open = new Set<http.ServerResponse>()
  const proxy = {
    url: '',
    /** The query of every stream request. */
    asked: [] as string[],
    /** Answers the next stream request with this status in place of the server. */
    refuseNext: undefined as number | undefined,
    delayMs: 0,
    /** Ends every open stream, as a proxy with a time limit does. */
    cut: () => open.forEach((response) => response.end()),
    close: () => { server.closeAllConnections(); server.close() },
  }
  const server = http.createServer(async (request, response) => {
    if (request.url!.startsWith(streamPath) && request.method === 'GET') {
      proxy.asked.push(request.url!.split('?')[1]!)
      if (proxy.refuseNext) {
        response.writeHead(proxy.refuseNext, { 'Content-Type': 'text/plain' }).end('page not found')
        proxy.refuseNext = undefined
        return
      }
      open.add(response)
      response.on('close', () => open.delete(response))
      if (proxy.delayMs) await new Promise((resolve) => setTimeout(resolve, proxy.delayMs))
    }
    const headers = { ...request.headers, host, ...(request.headers.origin ? { origin: target } : {}) }
    const upstream = http.request({ hostname, port, path: request.url, method: request.method, headers }, (answer) => {
      response.writeHead(answer.statusCode!, answer.headers)
      answer.pipe(response)
    })
    upstream.on('error', () => response.destroy())
    response.on('close', () => upstream.destroy())
    request.pipe(upstream)
  })
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  proxy.url = `http://127.0.0.1:${(server.address() as AddressInfo).port}`
  return proxy
}
