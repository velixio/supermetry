import { useState } from 'react'

import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import type { ReplayStorageSettings } from '@/lib/replay-api'
import { pagesSiteReplay } from '@/messages/pagesSiteReplay'

import { oldStoragePlace } from './oldStoragePlace'

type OldStorage = NonNullable<ReplayStorageSettings['old_storage']>

export function OldReplayStorage({
  storage,
  stopping,
  onStop,
}: {
  storage: OldStorage
  stopping: boolean
  onStop: (place: string, notCopied: number | null) => void
}) {
  const t = pagesSiteReplay.storage
  const [confirming, setConfirming] = useState(false)
  const place = oldStoragePlace(storage)
  const canStop = storage.state === 'files_left' || storage.state === 'unreachable' || storage.state === 'refuses_deletions'
  const notCopied = storage.not_copied
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t.oldTitle}</CardTitle>
        <CardDescription className="break-words">
          {storage.state === 'not_begun' ? t.oldNotBegun(place)
            : storage.state === 'moving' ? t.oldMoving(place)
              : storage.state === 'files_left' ? t.oldLeft(storage.files, place)
                : storage.state === 'refuses_deletions' ? t.oldRefuses(place) : t.oldUnreachable(place)}
        </CardDescription>
        {storage.state === 'moving' || storage.state === 'unreachable' ? (
          <CardDescription>
            {notCopied === null ? (storage.state === 'unreachable' ? t.oldNotCopiedUnknown : null) : notCopied > 0 ? t.oldNotCopied(notCopied) : null}
          </CardDescription>
        ) : null}
        {storage.other_files > 0 ? (
          <CardDescription className="break-words">{t.oldOthers(storage.other_files, storage.other_names.join(', '))}</CardDescription>
        ) : null}
        {storage.state === 'moving' && storage.failed_files > 0 ? (
          <CardDescription className="break-words">{t.oldFailed(storage.failed_files, storage.failed_names.join(', '))}</CardDescription>
        ) : null}
        {storage.state === 'moving' && storage.refused_files > 0 ? (
          <CardDescription className="break-words">{t.oldRefusing(storage.refused_files, place)}</CardDescription>
        ) : null}
        {storage.state === 'moving' && storage.failed_files + storage.refused_files > 0 ? (
          <CardDescription className="break-words">{t.oldFailedWayOut(place)}</CardDescription>
        ) : null}
      </CardHeader>
      {canStop ? (
        <CardContent>
          <Button disabled={stopping} variant="outline" onClick={() => setConfirming(true)}>{t.stopOld}</Button>
        </CardContent>
      ) : null}
      <AlertDialog open={confirming} onOpenChange={setConfirming}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{t.stopOldTitle}</AlertDialogTitle>
            <AlertDialogDescription className="break-words">{t.stopOldDescription(place)}</AlertDialogDescription>
            <p className="break-words text-sm font-medium">
              {notCopied === null ? t.stopOldUnknown : notCopied > 0 ? t.stopOldNotCopied(notCopied) : t.stopOldAllCopied}
            </p>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{t.cancel}</AlertDialogCancel>
            <AlertDialogAction disabled={stopping} variant="destructive" onClick={() => onStop(storage.place, notCopied)}>{t.stopOld}</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </Card>
  )
}
