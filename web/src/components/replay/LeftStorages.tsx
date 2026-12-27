import { useState, type ReactNode } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { toast } from 'sonner'

import { ConfirmDangerDialog } from '@/components/ConfirmDangerDialog'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { fmt } from '@/lib/format'
import { browserZone } from '@/lib/localTime'
import {
  addLeftStorage,
  confirmLeftStorage,
  confirmLeftStorageFilesGone,
  dismissEarlierStorage,
  removeLeftStorage,
  ReplayApiError,
  setLeftStorageKeys,
  type EarlierStorage,
  type LeftStorage,
  type LeftStorages as LeftStorageList,
} from '@/lib/replay-api'
import { useReauth } from '@/lib/useReauth'
import { pagesLeftStorage } from '@/messages/pagesLeftStorage'

import { isAnswerLost, replayKeys, useChangeLeftStorages, useLeftStorages } from './api'
import { AddStorageDialog, StorageKeysDialog } from './LeftStorageForms'
import { keptReason, needsAdministrator, storageActions, storageLabel, type StorageAction } from './leftStorageState'

type Change = (change: () => Promise<LeftStorageList>, still?: (list: LeftStorageList) => boolean, tellsLost?: boolean) => Promise<void>

/** The storages that the server used before: what waits for the administrator comes first. */
export function LeftStorages() {
  const t = pagesLeftStorage
  const list = useLeftStorages()
  const { withReauth, reauthDialog } = useReauth()
  const change = useChangeLeftStorages(withReauth)
  // A later load that fails keeps the list, with the dialogs that are open and what was typed there.
  if (!list.data) {
    // An older server does not have the list.
    if (!list.isError || (list.error instanceof ReplayApiError && list.error.status === 404)) return null
    return (
      <div role="alert" className="flex flex-col items-start gap-2 text-sm">
        <p className="text-destructive">{t.loadFailed} {list.error.message}</p>
        <Button type="button" variant="outline" className="max-sm:min-h-11" onClick={() => void list.refetch()}>{t.retry}</Button>
      </div>
    )
  }
  const { storages, earlier } = list.data
  const waiting = storages.filter(needsAdministrator)
  const others = storages.filter((storage) => !needsAdministrator(storage))
  const kept = others.filter(keptReason)
  const sorted = [...waiting, ...kept, ...others.filter((storage) => !keptReason(storage))]
  const count = waiting.length + earlier.length
  return (
    <>
      {sorted.length + earlier.length > 0 ? (
        <section aria-labelledby="left-storages" className="flex flex-col gap-4 rounded-lg bg-card p-5">
          <div className="flex flex-col gap-1">
            <h2 id="left-storages" className="text-lg font-semibold">{t.title}</h2>
            {/* A storage that stays on the list has its own sentence about what to do. */}
            {count > 0 || kept.length === 0 ? <p className="text-sm font-medium">{count > 0 ? t.waiting(count) : t.nothingWaiting}</p> : null}
            <p className="text-sm text-muted-foreground">{t.description}</p>
          </div>
          {sorted.length > 0 ? (
            <ul aria-labelledby="left-storages" className="flex flex-col gap-3">
              {sorted.map((storage) => <StorageItem key={storage.id} storage={storage} change={change} />)}
            </ul>
          ) : null}
          {earlier.length > 0 ? (
            <div className="flex flex-col gap-3">
              <div>
                <h3 id="earlier-storages" className="font-medium">{t.earlierTitle}</h3>
                <p className="text-sm text-muted-foreground">{t.earlierDescription}</p>
              </div>
              <ul aria-labelledby="earlier-storages" className="flex flex-col gap-3">
                {earlier.map((storage) => <EarlierItem key={storage.place} storage={storage} change={change} />)}
              </ul>
            </div>
          ) : null}
        </section>
      ) : null}
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm text-muted-foreground">
        <span>{t.addHint}</span>
        <AddStorage change={change} label={t.add} variant="link" />
      </div>
      {reauthDialog}
    </>
  )
}

/** Whether a list still has the button of an action, so that its dialog is there to show a refusal. */
const offers = ({ id }: LeftStorage, action: StorageAction) => (list: LeftStorageList) =>
  list.storages.some((entry) => entry.id === id && storageActions(entry).includes(action))

const itemClass = 'flex min-w-0 flex-col gap-3 rounded-md border border-border p-4 text-sm'
const buttonClass = 'h-auto min-h-8 max-w-full whitespace-normal max-sm:min-h-11'

function Place({ children }: { children: string }) {
  return <bdi className="font-mono wrap-anywhere">{children}</bdi>
}

function StorageItem({ storage, change }: { storage: LeftStorage; change: Change }) {
  const t = pagesLeftStorage
  const { state, error, backend } = storage
  const label = storageLabel(storage)
  const actions = storageActions(storage)
  const name = backend === 'unknown' ? t.unknownPlace : storage.place
  const zone = browserZone()
  const kept = keptReason(storage)
  const missing = kept === 'files_vanished'
  const reason = error && error !== 'other_installation' && error !== 'not_confirmed' && error !== 'files_vanished' && state !== 'refuses_deletions' ? t.errors[error] : null
  const meaning = label === 'foreign' ? t.meaning.foreign
    : missing && state !== 'refuses_deletions' ? null
      : kept && state === 'ok' ? null
        : state === 'in_use' && error ? t.meaning.in_use_waiting : t.meaning[state]
  const uncounted = kept === 'not_readable' || kept === 'count_unfinished' || kept === 'count_failed'
  const empty = storage.files === 0
  const counted = storage.files !== null && storage.counted_at && !(empty && kept) ? { files: storage.files, at: storage.counted_at } : null
  return (
    <li className={itemClass}>
      <div className="flex flex-wrap items-center gap-2">
        <h3 className="min-w-0 font-medium"><Place>{name}</Place></h3>
        <Badge variant={needsAdministrator(storage) ? 'destructive' : 'secondary'}>{t.states[label]}</Badge>
      </div>
      {reason ? <p>{reason}</p> : null}
      {meaning ? <p>{meaning}</p> : null}
      {kept ? <p>{t.kept[kept]}{uncounted ? ` ${t.keptSure}` : null}</p> : null}
      {state === 'unconfirmed' && actions.includes('keys') ? <p>{t.meaning.needsKeys}</p> : null}
      {storage.pending_deletions > 0 ? <p>{t.pending(storage.pending_deletions)}</p> : null}
      {storage.unknown_files ? <p>{t.unknownFiles(storage.unknown_files, fmt.bytes(storage.unknown_bytes ?? 0))}</p> : null}
      {empty && !kept && (state === 'ok' || state === 'refuses_deletions') ? <p className="text-muted-foreground">{t.noFiles}</p> : null}
      <dl className="grid gap-x-4 gap-y-1 sm:grid-cols-[auto_minmax(0,1fr)]">
        <Row label={t.since}><Time value={storage.left_at} zone={zone} /></Row>
        <Row label={t.lastOK}>{storage.last_ok_at ? <Time value={storage.last_ok_at} zone={zone} /> : t.never}</Row>
        {storage.vanished_kinds.length > 0 ? <Row label={t.missing}><Place>{storage.vanished_kinds.join(', ')}</Place></Row> : null}
        {counted ? <Row label={t.files}>{t.counted(fmt.number(counted.files), fmt.dateTime(counted.at, zone))}</Row> : null}
        {kept && storage.count_tried_at && storage.count_tried_at !== counted?.at ? <Row label={t.countTried}><Time value={storage.count_tried_at} zone={zone} /></Row> : null}
        {storage.error_at ? <Row label={t.lastError}><Time value={storage.error_at} zone={zone} /></Row> : null}
      </dl>
      {actions.length > 0 ? (
        <div className="flex flex-wrap gap-2">
          {actions.includes('confirm') ? (
            <ConfirmDangerDialog
              trigger={<Button type="button" className={buttonClass}>{t.confirm}</Button>}
              title={t.confirmTitle}
              description={<>{t.confirmDescription(name)}<strong className="mt-2 block font-medium text-foreground">{t.confirmWarning}</strong></>}
              confirmLabel={t.confirm}
              showError
              onConfirm={async () => {
                await change(() => confirmLeftStorage(storage), offers(storage, 'confirm'))
                toast.success(t.confirmed)
              }}
            />
          ) : null}
          {actions.includes('keys') ? <Keys storage={storage} name={name} change={change} /> : null}
          {actions.includes('filesGone') ? (
            <ConfirmDangerDialog
              trigger={<Button type="button" variant="outline" className={buttonClass}>{t.filesGone}</Button>}
              title={t.filesGoneTitle}
              description={
                <>
                  {t.filesGoneDescription(name, storage.vanished_kinds.join(', '))}
                  <strong className="mt-2 block font-medium text-foreground">{t.filesGoneWarning}</strong>
                  <span className="mt-2 block">{t.filesGoneStays}</span>
                </>
              }
              confirmLabel={t.filesGone}
              showError
              onConfirm={async () => {
                await change(() => confirmLeftStorageFilesGone(storage), offers(storage, 'filesGone'))
                toast.success(t.filesGoneDone)
              }}
            />
          ) : null}
          {actions.includes('giveUp') ? <GiveUp storage={storage} name={name} change={change} /> : null}
        </div>
      ) : null}
    </li>
  )
}

function Keys({ storage, name, change }: { storage: LeftStorage; name: string; change: Change }) {
  const t = pagesLeftStorage
  const [open, setOpen] = useState(false)
  return (
    <>
      <Button type="button" variant="outline" className={buttonClass} onClick={() => setOpen(true)}>{t.keys}</Button>
      <StorageKeysDialog
        open={open}
        onOpenChange={setOpen}
        place={name}
        onSave={async (values) => {
          await change(() => setLeftStorageKeys(storage, values), offers(storage, 'keys'))
          toast.success(t.keysSaved)
        }}
      />
    </>
  )
}

function GiveUp({ storage, name, change }: { storage: LeftStorage; name: string; change: Change }) {
  const t = pagesLeftStorage
  const kept = keptReason(storage)
  const away = storage.state === 'away' && !kept
  const warnings = t.keptWarning
  const client = useQueryClient()
  return (
    <ConfirmDangerDialog
      trigger={<Button type="button" variant="outline" className={buttonClass}>{away ? t.gone : t.takeOff}</Button>}
      title={away ? t.goneTitle : t.takeOffTitle}
      description={
        <>
          {storage.error === 'other_installation' ? t.goneForeign(name) : t.goneDescription(name)}
          {kept ? <strong className="mt-2 block font-medium text-foreground">{kept === 'count_unfinished' || kept === 'count_failed' ? warnings.uncounted : warnings[kept]}</strong> : null}
          <span className="mt-2 block">{t.goneOpen}</span>
          <strong className="mt-2 block font-medium text-foreground">{t.gonePending(storage.pending_deletions)}</strong>
        </>
      }
      confirmText={storage.place}
      confirmLabel={away ? t.goneAction : t.takeOffAction}
      showError
      onConfirm={async () => {
        const entry = () => client.getQueryData<LeftStorageList>(replayKeys.leftStorages)?.storages.find(({ id }) => id === storage.id)
        try {
          await change(() => removeLeftStorage(storage), offers(storage, 'giveUp'), true)
        } catch (error) {
          // The list is loaded again by now. Without an answer it tells whether the storage was taken off.
          const now = entry()
          if (!now && isAnswerLost(error)) return void toast.success(t.goneDone)
          // The dialog is gone with its button, for example because the disk is back.
          if (now && isAnswerLost(error) && !offers(storage, 'giveUp')(client.getQueryData<LeftStorageList>(replayKeys.leftStorages)!)) toast.info(t.answerLost)
          // The dialog shows the new number and asks once more.
          throw now && error instanceof ReplayApiError && error.code === 'replay_left_deletions_changed' ? new Error(t.goneChanged(now.pending_deletions)) : error
        }
        toast.success(t.goneDone)
      }}
    />
  )
}

function EarlierItem({ storage, change }: { storage: EarlierStorage; change: Change }) {
  const t = pagesLeftStorage
  const still = (list: LeftStorageList) => list.earlier.some(({ place }) => place === storage.place)
  return (
    <li className={itemClass}>
      <h4 className="font-medium"><Place>{storage.place}</Place></h4>
      <dl className="grid gap-x-4 gap-y-1 sm:grid-cols-[auto_minmax(0,1fr)]">
        <Row label={t.earlierLeft}><Time value={storage.left_at} zone={browserZone()} /></Row>
      </dl>
      <div className="flex flex-wrap gap-2">
        <AddStorage change={change} label={t.earlierAdd} variant="default" earlier={storage} />
        <ConfirmDangerDialog
          trigger={<Button type="button" variant="outline" className={buttonClass}>{t.earlierDismiss}</Button>}
          title={t.earlierDismissTitle}
          description={t.earlierDismissDescription(storage.place)}
          confirmLabel={t.earlierDismiss}
          showError
          onConfirm={async () => {
            await change(() => dismissEarlierStorage(storage.place), still)
            toast.success(t.earlierDismissed)
          }}
        />
      </div>
    </li>
  )
}

function AddStorage({ change, label, variant, earlier }: { change: Change; label: string; variant: 'link' | 'default'; earlier?: EarlierStorage }) {
  const [open, setOpen] = useState(false)
  return (
    <>
      <Button type="button" variant={variant} className={variant === 'link' ? `${buttonClass} px-0` : buttonClass} onClick={() => setOpen(true)}>{label}</Button>
      <AddStorageDialog
        open={open}
        onOpenChange={setOpen}
        earlier={earlier}
        onAdd={async (input) => {
          await change(() => addLeftStorage(input), earlier && ((list) => list.earlier.some(({ place }) => place === earlier.place)))
          toast.success(pagesLeftStorage.added)
        }}
      />
    </>
  )
}

function Row({ label, children }: { label: string; children: ReactNode }) {
  return (
    <>
      <dt className="text-muted-foreground">{label}</dt>
      <dd>{children}</dd>
    </>
  )
}

function Time({ value, zone }: { value: string; zone: string }) {
  return <time dateTime={value}>{fmt.dateTime(value, zone)}</time>
}
