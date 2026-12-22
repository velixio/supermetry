import { useEffect, useId, useRef, useState } from 'react'
import { CheckIcon, CopyIcon } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { AuthScreen } from '@/features/auth/AuthScreen'
import { createAuthConfigApi, type AuthConfig } from '@/features/auth/api'
import { copyText } from '@/lib/clipboard'
import { routePagesAuth } from '@/messages/routePagesAuth'
import { uiFlows } from '@/messages/uiFlows'

// Until the first account exists, every start of the server prints a new <base URL>/setup?token=... line to its
// output (SetupURL in internal/platform/auth/setup.go). The unit is deploy/supermetry.service and the Compose service
// is "supermetry" in both deploy/docker-compose.yml and the installer's template. tail picks the newest link, the only
// one that still works. Compose needs sudo because the installer's .env is readable by root only.
export const setupLinkCommands = [
  { name: 'systemd', command: "sudo journalctl -u supermetry -o cat | grep 'setup?token=' | tail -n 1" },
  { name: 'Docker Compose', command: "sudo docker compose logs --no-log-prefix supermetry | grep 'setup?token=' | tail -n 1", compose: true },
]

/** True when a self-hoster still has to open the setup link; an operator does that for a managed instance. */
export const needsSetupHelp = (config: AuthConfig) => config.setup_required === true && config.managed !== true

/** Asks the server; a failed request is not a reason to claim that there is no account. */
export async function fetchNeedsSetupHelp(): Promise<boolean> {
  try { return needsSetupHelp(await createAuthConfigApi()()) } catch { return false }
}

function CommandBlock({ name, command, hint }: { name: string; command: string; hint?: string }) {
  const id = useId()
  const [copied, setCopied] = useState<'yes' | 'manual' | null>(null)
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  useEffect(() => () => clearTimeout(timer.current), [])

  async function copy() {
    clearTimeout(timer.current)
    // Clear first so a second copy is announced again.
    setCopied(null)
    const ok = await copyText(command)
    setCopied(ok ? 'yes' : 'manual')
    if (ok) timer.current = setTimeout(() => setCopied(null), 3_000)
  }

  return (
    <section aria-labelledby={`${id}-name`} className="flex min-w-0 flex-col gap-2">
      <h2 id={`${id}-name`} className="text-sm font-medium">{name}</h2>
      {hint ? <p className="text-sm text-muted-foreground">{hint}</p> : null}
      <pre dir="ltr" className="rounded-lg bg-muted p-3 text-start text-xs break-words whitespace-pre-wrap select-all"><code>{command}</code></pre>
      <div className="flex flex-wrap items-center gap-3">
        <Button type="button" size="sm" variant="outline" className="max-sm:min-h-11" id={`${id}-copy`} aria-labelledby={`${id}-copy ${id}-name`} onClick={() => void copy()}>
          {copied === 'yes' ? <CheckIcon data-icon="inline-start" /> : <CopyIcon data-icon="inline-start" />}
          {uiFlows.common.copy}
        </Button>
        <span role="status" className="text-sm text-muted-foreground">
          {copied === 'yes' ? uiFlows.common.copied : copied === 'manual' ? uiFlows.common.copyManual : null}
        </span>
      </div>
    </section>
  )
}

/**
 * Shown instead of a sign-in or sign-up form while the server has no account. It never shows the link itself.
 * Setup is usually completed in another tab, so coming back to this one asks the server again and calls onSetupDone.
 */
export function SetupHelp({ onSetupDone }: { onSetupDone: () => void }) {
  const t = routePagesAuth.setupHelp
  const done = useRef(onSetupDone)
  useEffect(() => { done.current = onSetupDone })

  useEffect(() => {
    let active = true
    const check = () => {
      if (document.visibilityState === 'hidden') return
      // A failed request says nothing about accounts, so the help stays.
      void createAuthConfigApi()().then((config) => { if (active && !needsSetupHelp(config)) done.current() }).catch(() => {})
    }
    window.addEventListener('focus', check)
    window.addEventListener('pageshow', check)
    document.addEventListener('visibilitychange', check)
    check() // setup may have finished while the page was still loading its first answer
    return () => {
      active = false
      window.removeEventListener('focus', check)
      window.removeEventListener('pageshow', check)
      document.removeEventListener('visibilitychange', check)
    }
  }, [])

  return (
    <AuthScreen title={t.title} description={t.intro}>
      {setupLinkCommands.map(({ name, command, compose }) => (
        <CommandBlock key={name} name={name} command={command} hint={compose ? t.composeFolder : undefined} />
      ))}
      <p className="text-sm text-muted-foreground">{t.restart}</p>
    </AuthScreen>
  )
}
