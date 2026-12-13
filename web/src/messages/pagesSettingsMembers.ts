import { registerCatalogue } from '@/lib/i18n'

// Strings of the members and invitations settings pages and of the access controls they share.
// Read them when rendering, never at module scope.
export const pagesSettingsMembers = {
  roles: {
    label: 'Member role',
    owner: 'Owner',
    admin: 'Admin',
    editor: 'Editor',
    viewer: 'Viewer',
  },
  access: {
    role: 'Role',
    projectAccess: 'Project access',
    allProjects: 'All current and future projects',
    selectedProjects: 'Selected projects',
    noProjects: 'No projects',
    // Formatted with interpolate().
    selectedCount: '{count, plural, one {# selected project} other {# selected projects}}',
    noProjectAccess: 'No project data access. Organization and account pages remain available.',
    sensitivePermissions: 'Sensitive data permissions',
    grants: {
      'profiles.read': { label: 'Read profiles', description: 'View identified visitors, traits, and profile history.' },
      'replay.read': { label: 'Watch replays', description: 'View recorded sessions and replay links.' },
      'data.export': { label: 'Export data', description: 'Download CSV and project exports. Sensitive exports also require the matching read permission.' },
    },
    includedInOwner: 'Included in the Owner role. Explicit grants are preserved if the role changes.',
    includedInAdmin: 'Included in the Admin role. Explicit grants are preserved if the role changes.',
  },
  members: {
    title: 'Members',
    description: 'Assign roles, project access, and sensitive data permissions.',
    unauthorized: 'Only organization owners and admins can manage members.',
  },
  invitations: {
    title: 'Invitations',
    description: 'Invite a teammate with the project access and permissions they need.',
    unauthorized: 'Only organization owners and admins can manage invitations.',
    email: 'Email',
    invite: 'Invite',
  },
}

registerCatalogue('pagesSettingsMembers', pagesSettingsMembers)
