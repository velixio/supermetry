import { fmt, registerCatalogue } from '@/lib/i18n'

// Fallback error messages of the API helpers, shown when the server gives no detail of its own.
// They are read when the error is raised, never at module scope.
export const dataErrors = {
  common: {
    emptyApiResponse: 'Empty API response',
    emptyResponse: 'The response was empty.',
    invalidAccount: 'The account response was invalid.',
    authUnavailable: 'Authentication configuration is unavailable',
    secondFactorLocked: fmt('Too many wrong codes. Try again in {minutes, plural, one {# minute} other {# minutes}}.', (minutes: number) => ({ minutes })),
    rateLimited: fmt('Too many attempts. Try again in {minutes, plural, one {# minute} other {# minutes}}.', (minutes: number) => ({ minutes })),
    rawRange: fmt('Details for this view are available from {date}. Older details are no longer kept.', (date: string) => ({ date })),
    queryTimeout: 'This took too long to load. Choose a shorter period or add a filter, or try again in a moment.',
    requestFailed: fmt('Request failed ({status})', (status: number) => ({ status })),
  },
  // A filter by a goal that the page or the report cannot use.
  goalFilter: {
    gone: 'This goal no longer exists.',
    goneHint: 'Remove the filter to see all numbers again.',
    unsupported: 'This page cannot filter by a goal. Remove the filter to see its numbers.',
    needsEvent: 'Revenue can only be filtered by a goal that an event reaches, not by one for a page. Remove the filter to see the numbers.',
    segment: 'Filters by a goal, which this page cannot do',
  },
  cohortFilter: {
    unsupported: 'This report cannot filter by cohort. Remove the cohort filter to see the report.',
    segment: 'This report does not support the cohort filter in this segment.',
  },
  replay: {
    empty: 'The replay response was empty.',
    invalidEvent: fmt('Invalid replay event on line {line}', (line: number) => ({ line })),
  },
  segments: {
    load: 'Could not load segments.',
    save: 'Could not save the segment.',
    remove: 'Could not delete the segment.',
    empty: 'The segment response was empty.',
  },
  journeys: {
    empty: 'The journey response was empty.',
  },
  funnels: {
    empty: 'The funnel response was empty.',
    emptyResult: 'The funnel result was empty.',
  },
  share: {
    unavailable: 'The shared dashboard could not be opened.',
    invalidDashboard: 'The shared dashboard returned an invalid response.',
    invalidSection: 'The shared section returned an invalid response.',
    invalidProject: 'The project was created, but its response was invalid.',
  },
  goals: {
    empty: 'The goal response was empty.',
  },
  heatmaps: {
    empty: 'The heatmap response was empty.',
  },
  profiles: {
    wrongSite: 'This profile does not belong to the selected site.',
  },
  dashboards: {
    empty: 'The dashboards response was empty.',
  },
  imports: {
    invalidResponse: 'The server returned an invalid import response',
    uploadFailed: 'Upload failed',
    uploadFailedStatus: fmt('Upload failed ({status})', (status: number) => ({ status })),
    previewFailed: fmt('Preview failed ({status})', (status: number) => ({ status })),
    exportFailed: fmt('Export failed ({status})', (status: number) => ({ status })),
  },
  realtime: {
    empty: 'The realtime response was empty.',
    emptySummary: 'The realtime summary response was empty.',
  },
  demo: {
    timezone: 'Your browser time zone is not supported.',
    create: 'The demo project could not be created.',
    dismiss: 'The demo prompt could not be dismissed.',
    heartbeat: 'The demo heartbeat could not be recorded.',
  },
  sessions: {
    emptyList: 'The sessions response was empty.',
    empty: 'The session response was empty.',
  },
  links: {
    load: 'Could not load links.',
    loadOne: 'Could not load the link.',
    clickStats: 'Could not load click statistics.',
    pixelSnippet: 'Could not build the pixel snippet.',
    impressionStats: 'Could not load impression statistics.',
    loadPixels: 'Could not load tracking pixels.',
    loadPixel: 'Could not load the tracking pixel.',
    createPixel: 'Could not create the tracking pixel.',
    renamePixel: 'Could not rename the tracking pixel.',
    deletePixel: 'Could not delete the tracking pixel.',
    create: 'Could not create the link.',
    save: 'Could not save the link.',
    remove: 'Could not delete the link.',
  },
  retention: {
    empty: 'The retention response was empty.',
  },
  cohorts: {
    load: 'Could not load cohorts.',
    save: 'Could not save the cohort.',
    duplicate: 'Could not duplicate the cohort.',
    remove: 'Could not delete the cohort.',
    evaluate: 'Could not evaluate the cohort.',
    powerUsers: 'Could not load power users.',
    empty: 'The cohort response was empty.',
    nothingToEvaluate: 'Nothing to evaluate.',
    emptyEvaluation: 'The evaluation response was empty.',
    emptyPowerUsers: 'The power users response was empty.',
  },
  annotations: {
    load: 'Could not load annotations.',
    create: 'Could not create the annotation.',
    update: 'Could not update the annotation.',
    remove: 'Could not delete the annotation.',
  },
}

registerCatalogue('dataErrors', dataErrors)
