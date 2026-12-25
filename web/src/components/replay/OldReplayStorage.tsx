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
  onStop: (place: string) => void
}) {
  const t = pagesSiteReplay.storage
  const [confirming, setConfirming] = useState(false)
  const place = oldStoragePlace(storage)
  const canStop = storage.state === 'files_left' || storage.state === 'unreachable'
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t.oldTitle}</CardTitle>
        <CardDescription className="break-words">
          {storage.state === 'not_begun' ? t.oldNotBegun(place)
            : storage.state === 'moving' ? t.oldMoving(place)
              : storage.state === 'files_left' ? t.oldLeft(storage.files, place) : t.oldUnreachable(place)}
        </CardDescription>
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
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{t.cancel}</AlertDialogCancel>
            <AlertDialogAction disabled={stopping} variant="destructive" onClick={() => onStop(storage.place)}>{t.stopOld}</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </Card>
  )
}
