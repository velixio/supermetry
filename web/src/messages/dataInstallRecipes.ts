import { fmt, registerCatalogue } from '@/lib/i18n'

// Text of the install and first-party proxy recipes: where each snippet goes and the note under it.
// Framework names, file names, commands and the snippets themselves stay as they are.
export const dataInstallRecipes = {
  labels: {
    nextjsProxy: 'Next.js proxy',
  },
  where: {
    html: 'Every page, inside <head>',
    npm: 'Your app entry point',
    wordpress: "Your theme's functions.php (or a header-injection plugin)",
    shopify: 'Online Store → Themes → Edit code → layout/theme.liquid',
    gtm: 'New tag → Custom HTML, trigger: All Pages',
    node: 'Server code (Node 18+)',
    express: 'Your Express app',
    curl: 'Any shell or backend job',
    python: 'Server code (requests)',
    go: 'Server code (net/http)',
    proxyNginx: "Your website's server block",
    proxyCaddy: 'Your Caddyfile',
    proxyCloudflare: fmt('A Worker on the route {route}', (route: string) => ({ route })),
    proxyNextjs: 'lib/supermetry.ts and four route files',
  },
  notes: {
    head: 'Paste it inside <head> so it loads on every page.',
    npm: 'Loads the tracker once; call track() anywhere afterwards.',
    react: 'Route changes are tracked automatically. Call useSupermetry() in any component to send events.',
    vue: 'Passing the router tracks every route change.',
    astro: 'With View Transitions, add the viewTransitions prop.',
    wordpress: 'Prefer a plugin? The Supermetry WordPress plugin adds a settings page, role exclusions, WooCommerce purchases and an ad blocker proxy: https://github.com/velixio/supermetry-wordpress',
    shopify: 'Paste it just before </head>. To also track checkout and purchases with revenue, add the Supermetry web pixel or app: https://github.com/velixio/supermetry/tree/main/sdk/shopify',
    forwardVisitor: 'Forward the browser and the address of the visitor, so that the event joins the right visit. Take the address only from the connection, or from a header that your own reverse proxy overwrites. Add the address of this server to SUPERMETRY_TRUSTED_PROXIES on your Supermetry server, unless it is on a private network.',
    curl: 'The browser and the address are examples. Send those of the real visitor, so that the event joins the right visit.',
    reactNative: 'appUrl is the base URL screens are reported under; its host must be an allowed host of this project.',
    trustedProxies: "Self-hosted: add this server's address to SUPERMETRY_TRUSTED_PROXIES on your Supermetry server, so it reads the visitor address from X-Forwarded-For instead of counting every visitor as your proxy. If you changed SUPERMETRY_EVENT_PATH, forward that path under /sm too.",
    proxyKey: 'Keep the proxy key on the server only (config file, environment or secret store). Never put it in HTML or client code.',
    proxyKeyCaddy: "Keep the proxy key on the server only (config file, environment or secret store). Never put it in HTML or client code. Set SUPERMETRY_PROXY_KEY in Caddy's environment.",
  },
}

registerCatalogue('dataInstallRecipes', dataInstallRecipes)
