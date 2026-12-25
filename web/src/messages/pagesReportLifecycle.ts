import { fmt, registerCatalogue } from '@/lib/i18n'

// Strings of organization and project lifecycle: rename, delete, restore. Read them when rendering, never at module scope.
export const pagesReportLifecycle = {
  orgName: {
    errors: {
      empty: 'Enter an organization name.',
      tooLong: 'Use 100 characters or fewer.',
      controlCharacters: 'Remove control characters from the name.',
      invalid: 'Enter a valid organization name.',
      failed: 'The organization could not be renamed.',
    },
    renamed: 'Organization renamed',
    title: 'Name',
    readOnlyDescription: 'Organization names are managed by owners and admins.',
    description: 'This name appears in the organization switcher.',
    label: 'Name',
    save: 'Save changes',
  },
  noOrg: {
    title: "You don't belong to an organization",
    description: 'Create one to start collecting analytics, or restore one below.',
    create: 'Create organization',
  },
  restore: {
    notRestorable: 'This can no longer be restored.',
    siteLimit: 'Your organization is at its project limit.',
    deletesOn: fmt('Deletes on {date}', (date: string) => ({ date })),
    restoreNamed: fmt('Restore {name}', (name: string) => ({ name })),
    restore: 'Restore',
  },
  deletedSites: {
    failed: 'The project could not be restored.',
    restored: 'Project restored',
    title: 'Scheduled for deletion',
    description: 'Restore a project before its permanent deletion date.',
  },
  deletedOrgs: {
    failed: 'The organization could not be restored.',
    restored: 'Organization restored',
    title: 'Organizations scheduled for deletion',
    description: 'Restore an organization before its permanent deletion date.',
    projects: fmt('Projects: {names}', (names: string) => ({ names })),
    empty: 'No organizations are scheduled for deletion.',
  },
  deleteOrg: {
    scheduled: fmt('Organization scheduled for deletion on {date}', (date: string) => ({ date })),
    title: 'Danger zone',
    description: 'Delete this organization and its projects.',
    trigger: 'Delete organization',
    dialogTitle: fmt('Delete {name}?', (name: string) => ({ name })),
    bodyRestorable: 'The organization stops collecting data now. You can restore it for 7 days; after that its data is permanently deleted.',
    bodyImmediate: 'The organization and any demo project data are deleted now.',
    bodyUnknown: 'The organization stops collecting data now. If one of its projects can still be restored, you can restore the organization for 7 days; otherwise its data is deleted now.',
    password: 'Current password',
    cancel: 'Cancel',
    confirm: 'Confirm deletion',
  },
}

registerCatalogue('pagesReportLifecycle', pagesReportLifecycle)
