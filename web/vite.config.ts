import { execFileSync } from 'node:child_process'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

import tailwindcss from '@tailwindcss/vite'
import { tanstackRouter } from '@tanstack/router-plugin/vite'
import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

import { devAllowedHosts } from './dev-hosts'

const rootDir = path.dirname(fileURLToPath(import.meta.url))

// The latest release tag, shown next to "dev" on development builds (see src/lib/version.ts).
function releaseTag(): string {
  try {
    return execFileSync('git', ['describe', '--tags', '--abbrev=0', '--match', 'v[0-9]*'], { cwd: rootDir, encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'] }).trim()
  } catch {
    return ''
  }
}

const localeFile = /[\\/]src[\\/]messages[\\/]locales[\\/]([a-z]{2})\.json$/

export default defineConfig({
  plugins: [
    tanstackRouter({
      target: 'react',
      autoCodeSplitting: true,
    }),
    react(),
    tailwindcss(),
  ],
  define: {
    __SUPERMETRY_RELEASE_TAG__: JSON.stringify(releaseTag()),
  },
  resolve: {
    alias: {
      '@': path.resolve(rootDir, 'src'),
    },
  },
  // make dev: the Go server (:8787) reverse-proxies the UI to this server, so the
  // browser only uses :8787. strictPort: fail loudly if :5173 is taken, because the
  // Go proxy expects the UI there. allowedHosts extends Vite's host check (never
  // disables it) with the SUPERMETRY_BASE_URL hostname, see dev-hosts.ts.
  server: { host: 'localhost', port: 5173, strictPort: true, allowedHosts: devAllowedHosts(process.env) },
  build: {
    manifest: true,
    rolldownOptions: {
      output: {
        // entriesAware appends the names of the pages to a chunk's name; the group's name is enough.
        chunkFileNames: (chunk) => `assets/${chunk.name.split('~')[0]}-[hash].js`,
        codeSplitting: {
          groups: [
            // One file per interface language: a translated start-up loads its whole language in a single request
            // instead of one request per catalogue. English is in the catalogues themselves and never loads these.
            { name: (id) => `locale-${localeFile.exec(id)?.[1]}`, test: localeFile, priority: 5 },
            // What every page needs: two libraries that rarely change, and our own start-up code.
            { name: 'vendor-react', test: /[\\/]node_modules[\\/](react|react-dom|scheduler)[\\/]/, priority: 4 },
            { name: 'vendor-tanstack', test: /[\\/]node_modules[\\/]@tanstack[\\/](react-query|query-core|react-router|router-core|history|react-store|store)[\\/]/, priority: 4 },
            { name: 'start', tags: ['$initial'], priority: 3 },
            // The rest of the interface libraries loads with the pages that use it. entriesAware keeps, for example,
            // the menus out of the sign-in page. Never raise the threshold of vendor-ui above 0: each file then has what the
            // same pages use, so it can only import files that at least those pages use, and no circle is possible.
            // Joining small files breaks that, and a page with files in a circle may not start (size-check.mjs looks for
            // it). The icons may be joined: they import the start-up code only, never each other.
            { name: 'vendor-ui', test: /[\\/]node_modules[\\/](@radix-ui|radix-ui|@floating-ui|react-remove-scroll|react-remove-scroll-bar|react-style-singleton|use-callback-ref|use-sidecar|aria-hidden)[\\/]/, priority: 2, entriesAware: true, entriesAwareMergeThreshold: 0 },
            { name: 'vendor-icons', test: /[\\/]node_modules[\\/]lucide-react[\\/]/, priority: 2, entriesAware: true, entriesAwareMergeThreshold: 10_000 },
          ],
        },
      },
    },
  },
})
