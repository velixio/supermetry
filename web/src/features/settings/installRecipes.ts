// Install recipes: one copy-ready snippet per framework, generated from the
// site's real tracker URL so nothing has to be edited by hand. Frameworks with an
// official @supermetry package use it with the site id and host filled in.

import type { operations } from '@/lib/api.gen'
import { dataInstallRecipes } from '@/messages/dataInstallRecipes'

export type SiteSnippet = operations['getSiteSnippet']['responses'][200]['content']['application/json']
export type TrackingPaths = Partial<Pick<SiteSnippet, 'tracker_path' | 'event_path'>>

const defaultTrackerPath = '/js/script.js'
const defaultEventPath = '/api/public/v1/events'

export type RecipeInput = {
  trackerPath?: string
  eventPath?: string
  publicId: string
  /** Absolute tracker URL, e.g. https://stats.supermetry.com/js/script.js */
  scriptUrl: string
  /** The hosts the project accepts events from. The examples use the first, because events from any other are refused. */
  allowedHosts?: readonly string[]
}

/** A host of the project for the example addresses. A wildcard accepts only subdomains, so it gets one. */
export function exampleHost(allowedHosts: readonly string[] | undefined): string {
  const host = allowedHosts?.find((item) => !item.startsWith('*.')) ?? allowedHosts?.[0]
  return host?.replace(/^\*\./, 'www.') ?? 'example.com'
}

export type RecipeLanguage = 'html' | 'tsx' | 'ts' | 'js' | 'php' | 'liquid' | 'sh' | 'python' | 'go' | 'nginx' | 'caddy'

export type Recipe = {
  id: string
  label: string
  group: 'browser' | 'server' | 'mobile' | 'proxy'
  /** Package install command, for recipes built on an @supermetry package. */
  install?: string
  /** File or place the snippet goes. */
  where: string
  note?: string
  language: RecipeLanguage
  code: string
}

/** Pulls the tracker URL and site id out of the server-generated script tag. */
export function parseSnippet(snippet: string | undefined, fallbackPublicId: string, fallbackOrigin: string, paths: TrackingPaths = {}): RecipeInput {
  const src = snippet?.match(/\bsrc="([^"]+)"/)?.[1]
  const site = snippet?.match(/\bdata-site="([^"]+)"/)?.[1]
  return {
    trackerPath: paths.tracker_path,
    eventPath: paths.event_path,
    publicId: site ?? fallbackPublicId,
    scriptUrl: src ? new URL(src, fallbackOrigin).toString() : `${fallbackOrigin}${paths.tracker_path || defaultTrackerPath}`,
  }
}

/** The Supermetry origin the npm packages take as `host`. */
export function trackerHost(scriptUrl: string): string {
  return new URL(scriptUrl).origin
}

export function eventsUrl(scriptUrl: string, eventPath = defaultEventPath): string {
  return `${trackerHost(scriptUrl)}${eventPath || defaultEventPath}`
}

const q = (value: string) => JSON.stringify(value)

// JSX attribute strings cannot contain escapes, so unusual values go through an
// expression container; ordinary ids and URLs keep the familiar quoted form.
const jsxAttr = (name: string, value: string) => (/^[A-Za-z0-9._:/?=&%#~+-]+$/.test(value) ? `${name}="${value}"` : `${name}={${q(value)}}`)

function sdkOptions({ scriptUrl, trackerPath, eventPath }: RecipeInput) {
  const customScript = trackerPath ? trackerPath !== defaultTrackerPath : scriptDir(scriptUrl) !== '/js'
  const events = eventsUrl(scriptUrl, eventPath)
  const browser: Record<string, string> = {}
  if (customScript) browser.src = scriptUrl
  if (eventPath && eventPath !== defaultEventPath) browser.api = events
  const server = browser.api ? `, endpoint: ${q(events)}` : ''
  return { browser, server, events }
}

export function buildRecipes(input: RecipeInput): Recipe[] {
  const { publicId, scriptUrl, allowedHosts } = input
  const page = `https://${exampleHost(allowedHosts)}`
  const tag = `<script defer data-site="${publicId}" src="${scriptUrl}"></script>`
  const { browser, server, events } = sdkOptions(input)
  const host = trackerHost(scriptUrl)
  const props = Object.entries({ site: publicId, host, ...browser }).map(([key, value]) => jsxAttr(key, value)).join(' ')
  const base = `site: ${q(publicId)}, host: ${q(host)}`
  const options = base + Object.entries(browser).map(([key, value]) => `, ${key}: ${q(value)}`).join('')
  const serverOptions = base + server
  const { where, notes } = dataInstallRecipes
  const headNote = notes.head
  return [
    { id: 'html', label: 'HTML', group: 'browser', where: where.html, language: 'html', code: tag },
    {
      id: 'npm', label: 'JavaScript (npm)', group: 'browser', install: 'npm install @supermetry/tracker', where: where.npm, language: 'ts',
      note: notes.npm,
      code: `import { init } from '@supermetry/tracker'

const supermetry = init({ ${options} })

supermetry.track('Signup', { plan: 'pro' })`,
    },
    {
      id: 'react', label: 'React', group: 'browser', install: 'npm install @supermetry/react', where: 'src/main.tsx', language: 'tsx',
      note: notes.react,
      code: `import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { SupermetryProvider } from '@supermetry/react'

import App from './App'

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <SupermetryProvider ${props}>
      <App />
    </SupermetryProvider>
  </StrictMode>,
)`,
    },
    {
      id: 'nextjs', label: 'Next.js', group: 'browser', install: 'npm install @supermetry/nextjs', where: 'app/layout.tsx', language: 'tsx',
      code: `import { Supermetry } from '@supermetry/nextjs'

export default function RootLayout({ children }: { children: React.ReactNode }) {
  return (
    <html lang="en">
      <body>
        <Supermetry ${props} />
        {children}
      </body>
    </html>
  )
}`,
    },
    {
      id: 'vue', label: 'Vue', group: 'browser', install: 'npm install @supermetry/vue', where: 'src/main.ts', language: 'ts',
      note: notes.vue,
      code: `import { createApp } from 'vue'
import { Supermetry } from '@supermetry/vue'

import App from './App.vue'
import router from './router'

createApp(App)
  .use(router)
  .use(Supermetry, { ${options}, router })
  .mount('#app')`,
    },
    {
      id: 'nuxt', label: 'Nuxt', group: 'browser', where: 'nuxt.config.ts', language: 'ts',
      code: `export default defineNuxtConfig({
  app: {
    head: {
      script: [{ src: ${q(scriptUrl)}, defer: true, 'data-site': ${q(publicId)} }],
    },
  },
})`,
    },
    { id: 'sveltekit', label: 'SvelteKit', group: 'browser', where: 'src/app.html', language: 'html', note: headNote, code: tag },
    {
      id: 'astro', label: 'Astro', group: 'browser', install: 'npm install @supermetry/astro', where: 'src/layouts/Layout.astro', language: 'html',
      note: notes.astro,
      code: `---
import Supermetry from '@supermetry/astro'
---

<html lang="en">
  <head>
    <Supermetry ${props} />
  </head>
  <body><slot /></body>
</html>`,
    },
    {
      id: 'remix', label: 'Remix', group: 'browser', install: 'npm install @supermetry/remix', where: 'app/root.tsx', language: 'tsx',
      code: `import { Links, Meta, Outlet, Scripts } from '@remix-run/react'
import { Supermetry } from '@supermetry/remix'

export default function App() {
  return (
    <html lang="en">
      <head>
        <Meta />
        <Links />
      </head>
      <body>
        <Outlet />
        <Supermetry ${props} />
        <Scripts />
      </body>
    </html>
  )
}`,
    },
    { id: 'angular', label: 'Angular', group: 'browser', where: 'src/index.html', language: 'html', note: headNote, code: tag },
    {
      id: 'wordpress', label: 'WordPress', group: 'browser', where: where.wordpress, language: 'php',
      note: notes.wordpress,
      code: `add_action('wp_head', function () {
    echo '<script defer data-site="${publicId}" src="${scriptUrl}"></script>';
});`,
    },
    {
      id: 'shopify', label: 'Shopify', group: 'browser', where: where.shopify, language: 'liquid',
      note: notes.shopify, code: tag,
    },
    {
      id: 'gtm', label: 'Google Tag Manager', group: 'browser', where: where.gtm, language: 'html',
      code: `<script>
  (function () {
    var s = document.createElement('script');
    s.defer = true;
    s.src = ${q(scriptUrl)};
    s.setAttribute('data-site', ${q(publicId)});
    document.head.appendChild(s);
  })();
</script>`,
    },
    {
      id: 'node', label: 'Node.js', group: 'server', install: 'npm install @supermetry/node', where: where.node, language: 'js',
      note: notes.forwardVisitor,
      code: `import { createServer } from 'node:http'
import { Supermetry } from '@supermetry/node'

const supermetry = new Supermetry({ ${serverOptions} })

createServer((req, res) => {
  supermetry.track('Signup', {
    url: ${q(`${page}/signup`)},
    props: { plan: 'pro' },
    userAgent: req.headers['user-agent'],
    // Behind a reverse proxy this is the address of the proxy. Read a header that
    // you make the proxy set, for example x-real-ip, and that it always overwrites.
    ip: req.socket.remoteAddress,
  })
  res.end('ok')
}).listen(3000)`,
    },
    {
      id: 'express', label: 'Express', group: 'server', install: 'npm install @supermetry/express', where: where.express, language: 'ts',
      note: notes.forwardVisitor,
      code: `import express from 'express'
import { supermetry } from '@supermetry/express'

const app = express()
// Only reverse proxies on this host or a private network may name the visitor.
app.set('trust proxy', 'loopback, linklocal, uniquelocal')
app.use(supermetry({ ${serverOptions}, trackPageviews: true }))

app.post('/api/signup', (req, res) => {
  req.supermetry.track('Signup', { props: { plan: 'pro' } })
  res.json({ ok: true })
})`,
    },
    {
      id: 'curl', label: 'curl', group: 'server', where: where.curl, language: 'sh',
      note: notes.curl,
      code: `curl -X POST ${events} \\
  -H "Content-Type: application/json" \\
  -H "User-Agent: Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36" \\
  -H "X-Forwarded-For: 203.0.113.7" \\
  -d '{"site":"${publicId}","name":"Signup","url":"${page}/signup","props":{"plan":"pro"}}'`,
    },
    {
      id: 'python', label: 'Python', group: 'server', where: where.python, language: 'python',
      note: notes.forwardVisitor,
      code: `import requests

def track(name, user_agent, client_ip, url, props=None):
    requests.post(
        ${q(events)},
        headers={"User-Agent": user_agent, "X-Forwarded-For": client_ip},
        json={"site": ${q(publicId)}, "name": name, "url": url, "props": props or {}},
        timeout=3,
    )`,
    },
    {
      id: 'go', label: 'Go', group: 'server', where: where.go, language: 'go',
      note: notes.forwardVisitor,
      code: `import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
)

func track(name string, r *http.Request, props map[string]string) error {
	// Behind a reverse proxy this is the address of the proxy. Read a header that
	// you make the proxy set, for example X-Real-IP, and that it always overwrites.
	visitor, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return err
	}
	// If the project has several hosts, send the one of the page here.
	body, err := json.Marshal(map[string]any{
		"site": ${q(publicId)}, "name": name, "url": ${q(page)} + r.URL.RequestURI(), "props": props,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, ${q(events)}, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", r.UserAgent())
	req.Header.Set("X-Forwarded-For", visitor)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		return fmt.Errorf("supermetry: %s", resp.Status)
	}
	return nil
}`,
    },
    {
      id: 'react-native', label: 'React Native', group: 'mobile', install: 'npm install @supermetry/react-native @react-native-async-storage/async-storage',
      where: 'App.tsx', language: 'tsx',
      note: notes.reactNative,
      code: `import AsyncStorage from '@react-native-async-storage/async-storage'
import { NavigationContainer, useNavigationContainerRef } from '@react-navigation/native'
import { SupermetryProvider, createSupermetry, trackNavigation } from '@supermetry/react-native'

const supermetry = createSupermetry({
  ${serverOptions},
  appUrl: ${q(page)},
  storage: AsyncStorage,
})

export default function App() {
  const navigationRef = useNavigationContainerRef()
  return (
    <SupermetryProvider client={supermetry}>
      <NavigationContainer ref={navigationRef} {...trackNavigation(supermetry, navigationRef)}>
        {/* screens */}
      </NavigationContainer>
    </SupermetryProvider>
  )
}`,
    },
  ]
}

/** A prompt to paste into an AI coding assistant, with this site's real values. */
export function aiInstallPrompt(input: RecipeInput): string {
  const { publicId, scriptUrl } = input
  const { browser, server, events } = sdkOptions(input)
  const attrs = Object.entries(browser).map(([key, value]) => ` ${jsxAttr(key, value)}`).join('')
  const overrides = Object.entries(browser).map(([key, value]) => `, ${key}: ${q(value)}`).join('')
  const host = trackerHost(scriptUrl)
  return `Add Supermetry analytics to this project.

Project ID: ${publicId}
Host: ${host}

1. Detect the framework and use its official package, passing site and host:
   - React: @supermetry/react (<SupermetryProvider site host${attrs}> around the app)
   - Next.js App Router: @supermetry/nextjs (<Supermetry site host${attrs} /> in app/layout.tsx)
   - Vue 3: @supermetry/vue (app.use(Supermetry, { site, host${overrides}, router }))
   - Astro: @supermetry/astro (<Supermetry site host${attrs} /> in the layout <head>)
   - Remix / React Router 7: @supermetry/remix (<Supermetry site host${attrs} /> in app/root.tsx)
   - Other browser JavaScript: @supermetry/tracker (init({ site, host${overrides} }))
   - Node.js server: @supermetry/node${server}; Express: @supermetry/express${server}
   - React Native: @supermetry/react-native${server}
   Install it with the project's package manager.
2. If no package fits (plain HTML, WordPress, Shopify, other stacks), add this tag to every page's <head>:
   <script defer data-site="${publicId}" src="${scriptUrl}"></script>
3. Server-side events: POST JSON to ${events} and forward the visitor's User-Agent and X-Forwarded-For.
4. Load the tracker once, on every page, so pageviews are not counted twice.
5. Package docs: https://github.com/velixio/supermetry/tree/main/sdk

When done, tell me which files you changed.`
}

// First-party proxy recipes: the customer's own server forwards the tracking
// paths, under PROXY_PREFIX, to the Supermetry host, so blockers that block
// the Supermetry domain see only the customer's domain. On a managed (Cloud)
// instance each recipe sends the site's proxy key and the visitor's address so
// Cloud counts real visitors; self-hosted instances trust X-Forwarded-For from
// SUPERMETRY_TRUSTED_PROXIES instead.

export const PROXY_PREFIX = '/sm'

/**
 * The directory per-site scripts are served from, taken from the real script
 * URL: "/js" by default, or the directory of SUPERMETRY_TRACKER_PATH.
 */
function scriptDir(scriptUrl: string): string {
  const pathname = new URL(scriptUrl).pathname
  const dir = pathname.slice(0, pathname.lastIndexOf('/'))
  return dir
}

export function firstPartySnippet({ publicId, scriptUrl }: RecipeInput): string {
  return `<script defer src="${PROXY_PREFIX}${scriptDir(scriptUrl)}/${publicId}.js"></script>`
}

export function buildProxyRecipes(input: RecipeInput, { managed }: { managed: boolean }): Recipe[] {
  const host = trackerHost(input.scriptUrl)
  const hostname = new URL(host).host
  const p = PROXY_PREFIX
  const dir = scriptDir(input.scriptUrl)
  const prefixes = ['px/', 'api/public/', 'api/replay/']
  const files = ['replay.js']
  if (dir) prefixes.unshift(dir.slice(1) + '/')
  else files.push(input.publicId + '.js')
  const proxyOptions = []
  if (input.trackerPath && input.trackerPath !== defaultTrackerPath) proxyOptions.push(`trackerPath: ${q(input.trackerPath)}`)
  if (input.eventPath && input.eventPath !== defaultEventPath) {
    files.push(input.eventPath.slice(1))
    proxyOptions.push(`eventPath: ${q(input.eventPath)}`)
  }
  const escapeRegex = (path: string) => path.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
  const matches = [...prefixes.map(escapeRegex), ...files.map(file => escapeRegex(file) + '$')]
  const paths = [...prefixes.map(prefix => prefix + '*'), ...files]
  const { labels, where, notes } = dataInstallRecipes
  const note = managed ? notes.proxyKey : notes.trustedProxies

  const nginxKey = managed ? `    proxy_set_header X-Supermetry-Proxy-Key $sm_key;
    proxy_set_header X-Supermetry-Client-IP $remote_addr;   # overwrites any value from the browser
` : ''
  const nginx = `${managed ? `# The proxy key stays in this file (or an include only nginx can read).
set $sm_key "smpk_REPLACE_WITH_YOUR_KEY";

` : ''}# Forward only the tracking paths, never the whole app.
location ~ ^${p}/(${matches.join('|')}) {
    rewrite ^${p}/(.*)$ /$1 break;
    proxy_pass ${host};
    proxy_ssl_server_name on;
    client_max_body_size 2m;                                 # session replay uploads
    proxy_set_header Host ${hostname};
${nginxKey}    proxy_set_header X-Forwarded-For $remote_addr;
    proxy_set_header Cookie "";                              # tracking needs no cookies
}`

  const caddyKey = managed ? `			header_up X-Supermetry-Proxy-Key {env.SUPERMETRY_PROXY_KEY}
			header_up X-Supermetry-Client-IP {client_ip}
` : ''
  const caddy = `your-site.example {
	@supermetry path ${paths.map(path => `${p}/${path}`).join(' ')}
	handle @supermetry {
		uri strip_prefix ${p}
		reverse_proxy ${host} {
			header_up Host ${hostname}
${caddyKey}			header_up X-Forwarded-For {client_ip}
			header_up -Cookie
		}
	}
}`

  const workerKey = managed ? `const visitor = request.headers.get('CF-Connecting-IP')
headers.delete('X-Supermetry-Client-IP') // never pass on what the browser sent
if (visitor) {
  headers.set('X-Supermetry-Proxy-Key', env.SUPERMETRY_PROXY_KEY)
  headers.set('X-Supermetry-Client-IP', visitor)
}` : `const visitor = request.headers.get('CF-Connecting-IP')
if (visitor) headers.set('X-Forwarded-For', visitor)`
  const worker = `// Route: your-site.example${p}/*${managed ? `
// Secret: wrangler secret put SUPERMETRY_PROXY_KEY` : ''}
const prefixes = [${prefixes.map((path) => q(`${p}/${path}`)).join(', ')}]
const files = [${files.map(path => q(`${p}/${path}`)).join(', ')}]

export default {
  async fetch(request, env) {
    const url = new URL(request.url)
    const path = url.pathname
    if (!files.includes(path) && !prefixes.some((prefix) => path.startsWith(prefix))) {
      return new Response('Not found', { status: 404 })
    }
    const target = new URL(path.slice(${p.length}) + url.search, ${q(host)})
    const headers = new Headers(request.headers)
    headers.delete('Cookie')
${workerKey.replace(/^/gm, '    ')}
    return fetch(target, { method: request.method, headers, body: request.body, redirect: 'manual' })
  },
}`

  const nextjs = `// lib/supermetry.ts
import { createSupermetryProxy } from '@supermetry/nextjs/proxy'

export const proxy = createSupermetryProxy({
  host: ${q(host)},${proxyOptions.map(option => `\n  ${option},`).join('')}${managed ? `
  proxyKey: process.env.SUPERMETRY_PROXY_KEY,
  // The visitor address from a header your platform sets and browsers cannot
  // (x-real-ip on Vercel; adjust for your host).
  getClientIp: (request) => request.headers.get('x-real-ip'),` : ''}
})

// Then add one route file per path, each re-exporting the proxy:
//   app/js/[file]/route.ts            export const { GET, HEAD } = proxy
//   app/api/public/v1/events/route.ts export const { POST } = proxy
//   app/replay.js/route.ts            export const { GET, HEAD } = proxy   (session replay)
//   app/api/replay/[...path]/route.ts export const { POST, PUT } = proxy  (session replay)
// and render <Supermetry site=${q(input.publicId)} host="" /> so the script loads from your origin.`

  return [
    { id: 'proxy-nginx', label: 'nginx', group: 'proxy', where: where.proxyNginx, language: 'nginx', note, code: nginx },
    { id: 'proxy-caddy', label: 'Caddy', group: 'proxy', where: where.proxyCaddy, language: 'caddy', note: managed ? notes.proxyKeyCaddy : note, code: caddy },
    { id: 'proxy-cloudflare', label: 'Cloudflare Worker', group: 'proxy', where: where.proxyCloudflare(`your-site.example${p}/*`), language: 'js', note, code: worker },
    { id: 'proxy-nextjs', label: labels.nextjsProxy, group: 'proxy', install: 'npm install @supermetry/nextjs', where: where.proxyNextjs, language: 'ts', note, code: nextjs },
  ]
}
