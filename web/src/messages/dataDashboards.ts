import { registerCatalogue } from '@/lib/i18n'

// Titles the dashboard templates give their breakdown widgets when a new dashboard is created.
export const dataDashboards = {
  templateWidgets: {
    pages: 'Pages',
    sources: 'Sources',
    location: 'Location',
    environment: 'Environment',
    channels: 'Channels',
    campaigns: 'Campaigns',
    landingPages: 'Landing pages',
    devices: 'Devices',
    browsers: 'Browsers',
    countries: 'Countries',
  },
}

registerCatalogue('dataDashboards', dataDashboards)
