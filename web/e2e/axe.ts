import { existsSync } from 'node:fs'
import { createRequire } from 'node:module'

import type { Page } from '@playwright/test'

// axe-core is a dev dependency (MPL-2.0, test-only, never shipped), so the audits run in the
// normal e2e path. SUPERMETRY_AXE_PATH still points them at another axe.min.js build.
function resolveAxe(): string {
  const override = process.env.SUPERMETRY_AXE_PATH
  if (override) return override
  try {
    return createRequire(import.meta.url).resolve('axe-core/axe.min.js')
  } catch {
    return ''
  }
}

export const axePath = resolveAxe()
export const axeAvailable = axePath !== '' && existsSync(axePath)
export const axeMissing = 'axe-core is not installed: run bun install, or set SUPERMETRY_AXE_PATH to an axe.min.js'

// ---- Shared audit helpers (used by a11y-routes.spec.ts; the integrator runs them) ----

export type AxeImpact = 'minor' | 'moderate' | 'serious' | 'critical'
export type AxeNode = { target: string[]; html: string; failureSummary?: string }
export type AxeViolation = { id: string; impact: AxeImpact | null; help: string; nodes: AxeNode[] }

/** Impacts that fail the build. Moderate and minor are reported but do not fail. */
export const blockingImpacts: readonly AxeImpact[] = ['serious', 'critical']

// WCAG 2.0/2.1/2.2 A and AA rules, plus axe best practices.
export const axeTags = ['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa', 'wcag22aa', 'best-practice']

/** Runs axe on the current page (inject once per navigation) and returns all violations. */
export async function runAxe(page: Page, options: { exclude?: string[] } = {}): Promise<AxeViolation[]> {
  if (!axeAvailable) throw new Error(axeMissing)
  await page.addScriptTag({ path: axePath })
  return page.evaluate(
    async ({ tags, exclude }) => {
      const axe = (window as unknown as {
        axe: { run(ctx: unknown, opts: unknown): Promise<{ violations: AxeViolation[] }> }
      }).axe
      const context = exclude.length ? { exclude: exclude.map((s) => [s]) } : document
      return (await axe.run(context, { runOnly: { type: 'tag', values: tags } })).violations
    },
    { tags: axeTags, exclude: options.exclude ?? [] },
  )
}

export function blocking(violations: AxeViolation[]): AxeViolation[] {
  return violations.filter((v) => v.impact !== null && blockingImpacts.includes(v.impact))
}

/** One line per blocking violation, for the assertion message. */
export function describeViolations(violations: AxeViolation[]): string {
  return violations
    .map((v) => `${v.impact} ${v.id}: ${v.help} (${v.nodes.length} node(s), e.g. ${v.nodes[0]?.target.join(' ')})`)
    .join('\n')
}

/** The path and the main heading of the page, which an error page or another page does not have. */
export type AuditRoute = [path: string, heading: string]

/**
 * Route templates for the all-routes audit. `{org}` and `{site}` are filled from the e2e owner,
 * `{app}` with an app project: pages for apps show only one sentence in a web project. `{name}` is
 * the name of the project.
 * Add a path here when a route is added; routes that need extra fixture ids are left out on purpose.
 */
export const authenticatedAuditRoutes: AuditRoute[] = [
  ['/app/{org}/{site}', '{name}'],
  ['/app/{org}/{site}/realtime', 'Realtime'],
  ['/app/{org}/{site}/sessions', 'Sessions'],
  ['/app/{org}/{app}/users', 'Sessions & users'],
  ['/app/{org}/{site}/events', 'Events'],
  ['/app/{org}/{site}/goals', 'Goals'],
  ['/app/{org}/{site}/funnels', 'Funnels'],
  ['/app/{org}/{site}/journeys', 'User journeys'],
  ['/app/{org}/{site}/retention', 'Retention'],
  ['/app/{org}/{site}/cohorts', 'Cohorts'],
  ['/app/{org}/{site}/revenue', 'Revenue'],
  ['/app/{org}/{site}/vitals', 'Web Vitals'],
  ['/app/{org}/{app}/releases', 'Releases'],
  ['/app/{org}/{site}/install', '{name}'],
  ['/app/{org}/{site}/settings/general', 'Project settings'],
  ['/app/{org}/{site}/settings/installation', 'Installation'],
  ['/app/{org}/{site}/settings/integrations', 'Integrations'],
  ['/app/{org}/{site}/settings/imports', 'Imports & export'],
  ['/app/{org}/settings/members', 'Members'],
  ['/app/{org}/settings/invites', 'Invitations'],
  ['/app/{org}/settings/api-keys', 'API keys'],
  ['/app/{org}/settings/audit', 'Audit log'],
  ['/app/{org}/settings/notifications', 'Notifications'],
  ['/app/{org}/settings/replay-storage', 'Replay storage'],
  ['/app/account/profile', 'Profile'],
  ['/app/account/security', 'Account security'],
  ['/app/account/sessions', 'Active sessions'],
  ['/app/account/notifications', 'Notifications'],
]

export const publicAuditRoutes: AuditRoute[] = [
  ['/login', 'Sign in to Supermetry'],
  ['/signup', 'Create your Supermetry account'],
  ['/forgot', 'Reset your password'],
]
