import { Link } from '@tanstack/react-router'

import { useLeftStorages } from '@/components/replay/api'
import { needsAdministrator } from '@/components/replay/leftStorageState'
import { pagesReportHealth } from '@/messages/pagesReportHealth'

/**
 * One line if deletions do not reach a storage used before. The owner of the first organization can change that, who need
 * not be an administrator of the instance; the server refuses the list to all others.
 */
export function LeftStoragesNotice({ org }: { org: string }) {
  const t = pagesReportHealth.page
  const list = useLeftStorages()
  const count = (list.data?.storages.filter(needsAdministrator).length ?? 0) + (list.data?.earlier.length ?? 0)
  if (count === 0) return null
  return (
    <p role="status" className="rounded-md bg-muted/50 px-3 py-2 text-sm">
      {t.leftStorages(count)}{' '}
      <Link to="/app/$org/settings/replay-storage" params={{ org }} className="font-medium text-primary underline underline-offset-4">{t.leftStoragesLink}</Link>
    </p>
  )
}
