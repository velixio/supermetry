import { AppProjectForm } from '@/features/sites/AppProjectForm'
import { createAppDsn } from '@/features/sites/api'
import type { AppSiteInput, ManagedSite } from '@/features/sites/types'
import type { RetentionPolicy } from '@/lib/instanceConfig'
import { en } from '@/messages/en'

/** Creates the app and its first DSN. `onDone` then opens the setup page, which has the DSN in its snippets. */
export function AppCreateFlow({ orgId, createSite, retention, onDone }: {
  orgId: number
  createSite: (input: AppSiteInput) => Promise<ManagedSite>
  retention?: RetentionPolicy
  onDone: (site: ManagedSite) => void
}) {
  return (
    <AppProjectForm
      submitLabel={en.pixels.createApp}
      retention={retention}
      onSubmit={async (input) => {
        const site = await createSite(input)
        // The app is there in any case: without a DSN, the setup page says so and can create one.
        await createAppDsn(site.id, orgId).catch(() => undefined)
        onDone(site)
      }}
    />
  )
}
