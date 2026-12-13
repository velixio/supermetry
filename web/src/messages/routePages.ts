import { registerCatalogue } from '@/lib/i18n'

// Short strings shared by several route files. Text of one route lives in that route's own routePages* catalogue.
// Read them when rendering, never at module scope.
export const routePages = {
  appsOnly: 'This page is only for apps.',
  loadingProjects: 'Loading projects',
  accountLoadFailed: 'Your account could not be loaded.',
}

registerCatalogue('routePages', routePages)
