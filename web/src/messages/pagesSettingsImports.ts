import { fmt, registerCatalogue } from '@/lib/i18n'

// Strings of the project "Imports & export" page and of the organization export screens
// that uiSettings does not cover. Read them when rendering, never at module scope.
export const pagesSettingsImports = {
  page: {
    title: 'Imports & export',
    description: 'Bring historical aggregate data into this project or download a portable ZIP.',
    onlyManagers: 'Only owners and admins can import data.',
  },
  export: {
    title: 'Export project data',
    description: 'Download daily totals, dimensions, and custom events as CSV files in one ZIP.',
    events: 'Exports ignore Events filters and may include Web Vitals, but exclude time on page.',
    from: 'Export from',
    to: 'Export to',
    download: 'Download ZIP',
  },
  schedule: {
    testFailedWith: fmt('Connection failed: {error}', (error: string) => ({ error })),
  },
  bundle: {
    actions: {
      create: 'create',
      created: 'created',
      skip_exists: 'already exists, skipped',
      failed: 'failed',
      already_member: 'already a member',
      listed_only: 'listed only',
      not_invited: 'not invited',
      would_invite: 'would invite',
      invited: 'invited',
    },
    // One line of the import report: "<project>: <action>", then the counts, joined by commas.
    siteAction: fmt('{site}: {action}', (site: string, action: string) => ({ site, action })),
    goals: fmt('{count} goals', (count: number) => ({ count })),
    funnels: fmt('{count} funnels', (count: number) => ({ count })),
    segments: fmt('{count} segments', (count: number) => ({ count })),
    alerts: fmt('{count} alerts', (count: number) => ({ count })),
  },
}

registerCatalogue('pagesSettingsImports', pagesSettingsImports)
