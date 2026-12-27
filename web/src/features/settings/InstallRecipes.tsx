import { uiFlows } from '@/messages/uiFlows'
import { pagesSettingsInstall } from '@/messages/pagesSettingsInstall'
import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { CheckIcon, CopyIcon, SparklesIcon } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { copyText } from '@/lib/clipboard'
import { aiInstallPrompt, buildProxyRecipes, buildRecipes, firstPartySnippet, parseSnippet, trackerHost, type Recipe, type TrackingPaths } from './installRecipes'

export type VerifyResult = { status?: 'waiting' | 'receiving' | 'quiet'; lastSeenAt?: string | null }

const pollEveryMs = 3_000
const maxPolls = 20

type VerifyState = 'idle' | 'checking' | 'ok' | 'timeout' | 'error'

/** Polls the install status until an event newer than the click arrives. */
export function VerifyInstallation({ verify, intervalMs = pollEveryMs, troubleshooting }: { verify: () => Promise<VerifyResult | undefined>; intervalMs?: number; troubleshooting?: ReactNode }) {
  const [state, setState] = useState<VerifyState>('idle')
  const run = useRef(0)
  useEffect(() => () => { run.current += 1 }, [])

  async function start() {
    const mine = ++run.current
    const startedAt = Date.now()
    setState('checking')
    for (let attempt = 0; attempt < maxPolls; attempt++) {
      try {
        const result = await verify()
        if (mine !== run.current) return
        const seen = result?.lastSeenAt ? new Date(result.lastSeenAt).getTime() : 0
        if (result?.status === 'receiving' || seen >= startedAt) {
          setState('ok')
          return
        }
      } catch {
        if (mine === run.current) setState('error')
        return
      }
      await new Promise((resolve) => setTimeout(resolve, intervalMs))
      if (mine !== run.current) return
    }
    setState('timeout')
  }

  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center gap-3">
        <Button type="button" variant="outline" className="max-sm:min-h-11" disabled={state === 'checking'} onClick={() => void start()}>
          {pagesSettingsInstall.verify.button}
        </Button>
        <span role="status" className="text-sm text-muted-foreground">
          {state === 'checking' ? pagesSettingsInstall.verify.checking : null}
          {state === 'ok' ? pagesSettingsInstall.verify.ok : null}
          {state === 'timeout' ? pagesSettingsInstall.verify.timeout : null}
          {state === 'error' ? pagesSettingsInstall.verify.error : null}
        </span>
      </div>
      {state === 'timeout' && troubleshooting ? troubleshooting : null}
    </div>
  )
}

export function useCopyStatus(resetAfterMs = 3_000) {
  const [copied, setCopied] = useState<'yes' | 'manual' | null>(null)
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  useEffect(() => () => clearTimeout(timer.current), [])
  const copy = async (value: string) => {
    clearTimeout(timer.current)
    // Clear first so a second copy is announced again.
    setCopied(null)
    const ok = await copyText(value)
    setCopied(ok ? 'yes' : 'manual')
    if (ok) timer.current = setTimeout(() => setCopied(null), resetAfterMs)
    return ok
  }
  return { copied, copy }
}

export function CopyButton({ value, label }: { value: string; label: string }) {
  const { copied, copy } = useCopyStatus()
  return (
    <div className="flex items-center gap-3">
      <Button type="button" variant="outline" className="h-auto min-h-9 shrink whitespace-normal max-sm:min-h-11" onClick={() => void copy(value)}>
        {copied === 'yes' ? <CheckIcon data-icon="inline-start" /> : <CopyIcon data-icon="inline-start" />}
        {label}
      </Button>
      {copied ? <span role="status" className="text-sm text-muted-foreground">{copied === 'yes' ? uiFlows.common.copied : pagesSettingsInstall.copyManual}</span> : null}
    </div>
  )
}

function useRecipeInput(publicId: string, snippet?: string, paths?: TrackingPaths) {
  return useMemo(() => parseSnippet(snippet, publicId, window.location.origin, paths), [publicId, snippet, paths])
}

/** The two values every SDK needs, shown on their own so they are easy to find and copy. */
export function SiteDetails({ publicId, snippet }: { publicId: string; snippet?: string }) {
  const input = useRecipeInput(publicId, snippet)
  const host = trackerHost(input.scriptUrl)
  const m = pagesSettingsInstall.details
  const fields = [
    { key: 'project-id', label: m.projectId, copy: m.copyProjectId, value: input.publicId },
    { key: 'host', label: m.host, copy: m.copyHost, value: host },
  ]
  return (
    <section aria-labelledby="site-details-title" className="flex min-w-0 flex-col gap-3">
      <h2 id="site-details-title" className="text-lg font-semibold">{m.title}</h2>
      <p className="text-sm text-muted-foreground">
        {m.intro.beforeSite} <code>site</code> {m.intro.betweenSiteAndHost} <code>host</code>{m.intro.afterHost}
      </p>
      <dl className="grid min-w-0 gap-3 sm:grid-cols-2">
        {fields.map((field) => (
          <div key={field.key} className="flex min-w-0 flex-col gap-2 rounded-lg bg-muted/40 p-3">
            <dt className="text-sm font-medium">{field.label}</dt>
            <dd className="min-w-0 break-all rounded-md bg-muted px-3 py-2 font-mono text-sm select-all" aria-label={field.label}>{field.value}</dd>
            <dd><CopyButton value={field.value} label={field.copy} /></dd>
          </div>
        ))}
      </dl>
    </section>
  )
}

/** A ready-to-paste prompt for AI coding assistants, with this site's values filled in. */
export function AiInstallPrompt({ publicId, paths, snippet }: { publicId: string; paths?: TrackingPaths; snippet?: string }) {
  const input = useRecipeInput(publicId, snippet, paths)
  const prompt = useMemo(() => aiInstallPrompt(input), [input])
  return (
    <section aria-labelledby="ai-install-title" className="flex min-w-0 flex-col gap-3">
      <h2 id="ai-install-title" className="flex items-center gap-2 text-lg font-semibold"><SparklesIcon aria-hidden="true" className="size-4" />{pagesSettingsInstall.aiPrompt.title}</h2>
      <p className="text-sm text-muted-foreground">{pagesSettingsInstall.aiPrompt.description}</p>
      <pre dir="ltr" className="max-h-64 overflow-auto rounded-lg bg-muted p-3 text-xs whitespace-pre-wrap select-all" tabIndex={0} aria-label={pagesSettingsInstall.aiPrompt.label}><code>{prompt}</code></pre>
      <CopyButton value={prompt} label={pagesSettingsInstall.aiPrompt.copy} />
    </section>
  )
}

function RecipePanel({ recipe }: { recipe: Recipe }) {
  const m = pagesSettingsInstall.recipe
  return (
    <div className="flex min-w-0 flex-col gap-3">
      <p className="text-sm"><span className="font-medium">{m.where}</span> {recipe.where}</p>
      {recipe.note ? <p className="text-sm text-muted-foreground">{recipe.note}</p> : null}
      {recipe.install ? (
        <div className="flex min-w-0 flex-col gap-2">
          <p className="text-sm font-medium">{m.installStep}</p>
          <pre dir="ltr" className="overflow-x-auto rounded-lg bg-muted p-3 text-xs select-all" tabIndex={0} aria-label={m.installCommandLabel(recipe.label)}><code>{recipe.install}</code></pre>
          <CopyButton value={recipe.install} label={m.copyInstallCommand(recipe.label)} />
          <p className="text-sm font-medium">{m.addStep(recipe.where)}</p>
        </div>
      ) : null}
      <pre dir="ltr" className="overflow-x-auto rounded-lg bg-muted p-3 text-xs select-all" tabIndex={0} aria-label={m.snippetLabel(recipe.label)}><code>{recipe.code}</code></pre>
      <CopyButton value={recipe.code} label={m.copySnippet(recipe.label)} />
    </div>
  )
}

export function InstallRecipes({ publicId, paths, snippet, allowedHosts, verify, troubleshooting }: { publicId: string; paths?: TrackingPaths; snippet?: string; allowedHosts?: string[]; verify?: () => Promise<VerifyResult | undefined>; troubleshooting?: ReactNode }) {
  const input = useRecipeInput(publicId, snippet, paths)
  const recipes = useMemo(() => buildRecipes({ ...input, allowedHosts }), [input, allowedHosts])
  const groups: { label: string; items: Recipe[] }[] = [
    { label: pagesSettingsInstall.recipes.groups.browser, items: recipes.filter((recipe) => recipe.group === 'browser') },
    { label: pagesSettingsInstall.recipes.groups.server, items: recipes.filter((recipe) => recipe.group === 'server') },
    { label: pagesSettingsInstall.recipes.groups.mobile, items: recipes.filter((recipe) => recipe.group === 'mobile') },
  ]
  return (
    <section aria-labelledby="install-recipes-title" className="flex min-w-0 flex-col gap-3">
      <h2 id="install-recipes-title" className="text-lg font-semibold">{pagesSettingsInstall.recipes.title}</h2>
      <p className="text-sm text-muted-foreground">{pagesSettingsInstall.recipes.description}</p>
      <Tabs defaultValue="html" className="min-w-0">
        <TabsList aria-label={pagesSettingsInstall.recipes.methodLabel} className="group-data-[orientation=horizontal]/tabs:h-auto max-w-full flex-wrap justify-start">
          {groups.flatMap((group) => group.items).map((recipe) => (
            <TabsTrigger key={recipe.id} value={recipe.id} className="max-sm:h-11 px-3">{recipe.label}</TabsTrigger>
          ))}
        </TabsList>
        {recipes.map((recipe) => (
          <TabsContent key={recipe.id} value={recipe.id} className="min-w-0 pt-3"><RecipePanel recipe={recipe} /></TabsContent>
        ))}
      </Tabs>
      {verify ? <VerifyInstallation verify={verify} troubleshooting={troubleshooting} /> : null}
    </section>
  )
}

/**
 * How to count visitors whose ad blocker blocks the Supermetry domain: a
 * first-party proxy on the customer's own domain (with the Cloud proxy key on
 * managed instances), or server-side events.
 */
export function AdBlockerSetup({ publicId, paths, snippet, managed }: { publicId: string; paths?: TrackingPaths; snippet?: string; managed: boolean }) {
  const input = useRecipeInput(publicId, snippet, paths)
  const recipes = useMemo(() => buildProxyRecipes(input, { managed }), [input, managed])
  const tag = firstPartySnippet(input)
  let step = 0
  const m = pagesSettingsInstall.adBlockers
  return (
    <section aria-labelledby="ad-blockers-title" className="flex min-w-0 flex-col gap-3">
      <h2 id="ad-blockers-title" className="text-lg font-semibold">{m.title}</h2>
      <p className="text-sm text-muted-foreground">
        {m.intro}
      </p>

      <h3 className="font-medium">{m.proxyTitle}</h3>
      <p className="text-sm text-muted-foreground">
        {m.proxyBody.beforePath} <code>/sm/</code> {m.proxyBody.afterPath(trackerHost(input.scriptUrl))}
      </p>
      <ol className="flex min-w-0 flex-col gap-4">
        {managed ? (
          <li className="flex flex-col gap-1 text-sm">
            <p className="font-medium">{m.stepCreateKey(++step)}</p>
            <p className="text-muted-foreground">
              {m.createKeyBody}
            </p>
            <p><a className="font-medium text-foreground underline underline-offset-4" href={`/cloud/sites/${encodeURIComponent(input.publicId)}/proxy`}>{m.createKeyLink}</a></p>
          </li>
        ) : null}
        <li className="flex min-w-0 flex-col gap-2 text-sm">
          <p className="font-medium">{m.stepAddProxy(++step)}</p>
          <Tabs defaultValue={recipes[0]?.id} className="min-w-0">
            <TabsList aria-label={m.proxyServerLabel} className="group-data-[orientation=horizontal]/tabs:h-auto max-w-full flex-wrap justify-start">
              {recipes.map((recipe) => <TabsTrigger key={recipe.id} value={recipe.id} className="max-sm:h-11 px-3">{recipe.label}</TabsTrigger>)}
            </TabsList>
            {recipes.map((recipe) => (
              <TabsContent key={recipe.id} value={recipe.id} className="min-w-0 pt-3"><RecipePanel recipe={recipe} /></TabsContent>
            ))}
          </Tabs>
        </li>
        <li className="flex min-w-0 flex-col gap-2 text-sm">
          <p className="font-medium">{m.stepReplaceSnippet(++step)}</p>
          <p className="text-muted-foreground">{m.replaceSnippetBody.beforeCode} <code>host=&quot;&quot;</code> {m.replaceSnippetBody.afterCode}</p>
          <pre dir="ltr" className="overflow-x-auto rounded-lg bg-muted p-3 text-xs select-all" tabIndex={0} aria-label={m.firstPartyLabel}><code>{tag}</code></pre>
          <CopyButton value={tag} label={m.copyFirstParty} />
        </li>
      </ol>

      <h3 className="font-medium">{m.serverTitle}</h3>
      <p className="text-sm text-muted-foreground">
        {m.serverBody.beforeGroup} <span className="font-medium text-foreground">{pagesSettingsInstall.recipes.groups.server}</span> {m.serverBody.afterGroup}
      </p>
    </section>
  )
}
