import { useMutation } from '@tanstack/react-query'

import { Button } from '@/components/ui/button'
import { CopyButton } from '@/features/settings/InstallRecipes'
import { privateRequest } from '@/features/settings/privateApi'
import { appsMoreSetup as t } from '@/messages/appsMoreSetup'

/**
 * Sentry's organization-token layout, so users set only SENTRY_AUTH_TOKEN: the CLI reads the server URL and org from the payload.
 * Sentry clients split on underscores and want a 43 character secret, so the secret is the upload key without its underscores.
 */
export function formatUploadToken(key: string, org: string, url: string, issuedAt = Math.floor(Date.now() / 1000)): string {
  const payload = JSON.stringify({ iat: issuedAt, url, region_url: url, org })
  const bytes = new TextEncoder().encode(payload)
  const encoded = btoa(String.fromCharCode(...bytes))
  return `sntrys_${encoded}_${key.replace(/^pnl_/, '').replace('_', '')}`
}

/** The steps of docs/guide/source-maps.md; without the debug IDs of `inject`, the server matches a map only by release and file address. */
export function uploadCommands(token: string, siteId: number): string {
  return `npm install --save-dev @sentry/cli
export SENTRY_AUTH_TOKEN="${token}"
export SENTRY_PROJECT="${siteId}"
npx sentry-cli sourcemaps inject ./dist
npx sentry-cli sourcemaps upload --release my-app@1.0.0 ./dist`
}

/** Issues an API key limited to the releases:write scope and this app, shown once in the sntrys_ format. */
export function UploadTokenSection({ org, orgId, siteId, origin = window.location.origin }: { org: string; orgId: number; siteId: number; origin?: string }) {
  const create = useMutation({
    mutationFn: () => privateRequest<{ id: number; key: string }>('POST', `/api/private/orgs/${orgId}/api-keys`, {
      orgId,
      body: { name: 'Source map upload', scopes: ['releases:write'], site_ids: [siteId] },
    }),
  })
  const token = create.data ? formatUploadToken(create.data.key, org, origin) : ''
  const usage = uploadCommands(token, siteId)
  return (
    <section aria-labelledby="app-upload-title" className="flex min-w-0 flex-col gap-3">
      <h2 id="app-upload-title" className="text-lg font-semibold">{t.uploadToken.title}</h2>
      <p className="text-sm text-muted-foreground">
        {t.uploadToken.intro.beforeCli}<code>sentry-cli</code>{t.uploadToken.intro.afterCli}
      </p>
      {token ? (
        <>
          <p className="text-sm">{t.uploadToken.copyNow}</p>
          <pre role="group" dir="ltr" className="overflow-auto rounded-lg bg-muted p-3 text-xs break-all whitespace-pre-wrap select-all" tabIndex={0} aria-label={t.uploadToken.token}><code>{token}</code></pre>
          <CopyButton value={token} label={t.uploadToken.copy} />
          <p className="text-sm">{t.uploadToken.usage}</p>
          <pre role="group" dir="ltr" className="overflow-auto rounded-lg bg-muted p-3 text-xs" tabIndex={0} aria-label={t.uploadToken.command}><code>{usage}</code></pre>
        </>
      ) : (
        <div><Button type="button" variant="outline" disabled={create.isPending} onClick={() => create.mutate()}>{t.uploadToken.create}</Button></div>
      )}
      {create.error ? <p role="alert" className="text-sm text-destructive">{create.error.message}</p> : null}
    </section>
  )
}
