import { toast } from 'sonner'

import { ErrorState } from '@/components/ErrorState'
import { Skeleton } from '@/components/ui/skeleton'
import { isReauthRequired } from '@/lib/reauth'
import { ReplayApiError } from '@/lib/replay-api'
import { useReauth } from '@/lib/useReauth'
import { pagesSiteReplay } from '@/messages/pagesSiteReplay'

import { useReplayStorage, useSaveReplayStorage, useStopOldReplayStorage } from './api'
import { LeftStorages } from './LeftStorages'
import { OldReplayStorage } from './OldReplayStorage'
import { ReplayStorageForm } from './ReplayStorageForm'

/** Somebody who closes the confirmation knows why nothing happened. */
function showError(error: Error) {
  if (!(error instanceof ReplayApiError && isReauthRequired(error))) toast.error(error.message)
}

export function ReplayStoragePage() {
  const storage = useReplayStorage()
  const { withReauth, reauthDialog } = useReauth()
  const save = useSaveReplayStorage(withReauth)
  const stop = useStopOldReplayStorage(withReauth)
  if (storage.isPending) return <Skeleton className="h-96 w-full" />
  // A later load that fails keeps the page, with the dialogs that are open.
  if (!storage.data) return storage.error instanceof ReplayApiError && storage.error.status === 404
    ? null
    : <ErrorState level="page" detail={storage.error.message} onRetry={() => void storage.refetch()} />
  return (
    <div className="grid gap-6">
      <ReplayStorageForm
        saving={save.isPending}
        settings={storage.data}
        onSave={(settings, migrate) => save.mutate({ settings, migrate }, {
          onSuccess: () => toast.success(migrate ? pagesSiteReplay.storage.migrationStarted : pagesSiteReplay.storage.saved),
          onError: showError,
        })}
      />
      {storage.data.old_storage ? (
        <OldReplayStorage
          stopping={stop.isPending}
          storage={storage.data.old_storage}
          onStop={(place, notCopied) => stop.mutate({ place, notCopied }, {
            onSuccess: () => toast.success(pagesSiteReplay.storage.stopOldDone),
            onError: showError,
          })}
        />
      ) : null}
      <LeftStorages />
      {reauthDialog}
    </div>
  )
}
