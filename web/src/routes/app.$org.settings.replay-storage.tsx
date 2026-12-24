import { createFileRoute } from '@tanstack/react-router'

import { PageHeader } from '@/components/PageHeader'
import { ReplayStoragePage } from '@/components/replay/ReplayStoragePage'
import { subPageLabel } from '@/components/Sidebar'

export const Route = createFileRoute('/app/$org/settings/replay-storage')({ component: ReplayStorageRoute })

function ReplayStorageRoute() {
  return (
    <div className="flex min-w-0 flex-col gap-6">
      <PageHeader title={subPageLabel('replay-storage')} />
      <ReplayStoragePage />
    </div>
  )
}
