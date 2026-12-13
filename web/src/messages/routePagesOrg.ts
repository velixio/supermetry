import { registerCatalogue } from '@/lib/i18n'

// Strings of the organization routes: overview and "add project". Read them when rendering, never at module scope.
export const routePagesOrg = {
  overview: {
    description: 'Your organization access',
    role: 'Role:',
    noProjects: 'No project data access. An organization owner or admin can assign projects to your membership.',
    viewProjects: 'View your projects',
    accountSettings: 'Account settings',
  },
  newProject: {
    noPermission: 'You do not have permission to add projects.',
    description: 'Choose web analytics or count views where JavaScript cannot run.',
    submit: 'Add project',
  },
}

registerCatalogue('routePagesOrg', routePagesOrg)
