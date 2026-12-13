import { fmt, registerCatalogue } from '@/lib/i18n'

// Strings of the API reference page that are not in en.apiDocs. Read them when rendering, never at module scope.
export const pagesReportApiDocs = {
  loadFailed: fmt('OpenAPI document could not be loaded ({status})', (status: number) => ({ status })),
  empty: 'The API reference is empty.',
  endpointsNav: 'API endpoints',
  requestLanguage: 'Request language',
  tryRequest: {
    unavailable: 'Try it is available for read operations with a private dashboard equivalent.',
    project: 'Project',
    jsonBody: 'JSON body',
    sending: 'Sending…',
    send: 'Send request',
    response: 'Response',
    failed: 'Request failed',
  },
  reference: {
    parameters: 'Parameters',
    name: 'Name',
    location: 'Location',
    required: 'Required',
    description: 'Description',
    yes: 'Yes',
    no: 'No',
    noParameters: 'No parameters.',
    exampleRequest: 'Example request',
    exampleResponses: 'Example responses',
    noResponseExample: 'The response has no example in the specification.',
    schemas: 'Schemas',
    tryIt: 'Try it',
    tryItNote: 'Uses your signed-in session and the private API. API keys are never exposed in the browser.',
  },
}

registerCatalogue('pagesReportApiDocs', pagesReportApiDocs)
