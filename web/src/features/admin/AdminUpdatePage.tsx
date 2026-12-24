import { useState, type FormEvent } from 'react'
import { CircleAlertIcon, ExternalLinkIcon, InfoIcon, LoaderCircleIcon, RefreshCwIcon, WifiOffIcon } from 'lucide-react'

import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { SecondFactorField, secondFactorCode } from '@/components/SecondFactorField'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from '@/components/ui/card'
import { Dialog, DialogClose, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from '@/components/ui/dialog'
import { Field, FieldError, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { useMe } from '@/lib/me'
import { en } from '@/messages/en'
import { AdminPage, formatDate } from './AdminCommon'
import { UpdateHistory } from './UpdateHistory'
import { UpdateProgress } from './UpdateProgress'
import { useApplyUpdate, useCheckUpdate, useUpdateStatus, type AdminUpdateJob } from './adminApi'

const terminalStates = new Set<AdminUpdateJob['status']>(['complete', 'failed', 'recovery_required'])

function newIdempotencyKey() {
  const bytes = globalThis.crypto.getRandomValues(new Uint8Array(16))
  return Array.from(bytes, (byte) => byte.toString(16).padStart(2, '0')).join('')
}

// Whether the running version is the target of the update that failed, or a newer
// one: then someone has finished the recovery.
function runs(version: string | null | undefined, target: string) {
  const [running, wanted] = [version, target].map((value) => /^v?(\d+)\.(\d+)\.(\d+)$/.exec(value ?? '')?.slice(1).map(Number))
  if (!running || !wanted) return false
  const different = running.findIndex((part, index) => part !== wanted[index])
  return different < 0 || running[different]! > wanted[different]!
}

function VersionValue({ value }: { value: string | null | undefined }) {
  return <dd className="break-all text-sm font-medium">{value || en.admin.unknownVersion}</dd>
}

function deploymentLabel(mode: AdminUpdateJob['deployment_mode'] | undefined) {
  if (mode === 'binary') return en.admin.binaryInstallation
  if (mode === 'docker') return en.admin.dockerInstallation
  return en.admin.unknownInstallation
}

const installerCommand = 'curl -fsSL https://github.com/velixio/supermetry/releases/latest/download/install.sh | sudo sh -s -- --mode docker'

function failureReason(code: string | undefined) {
  if (code === 'image_not_pinned') return en.admin.updateFailedImage
  if (code === 'compose_override') return en.admin.updateFailedOverride
  if (code === 'several_containers') return en.admin.updateFailedSeveral
  if (code === 'compose_changed') return en.admin.updateFailedChanged
  if (code === 'database_unavailable') return en.admin.updateFailedDatabase
  if (code?.startsWith('interrupted')) return en.admin.updateFailedInterrupted
  return ''
}

// The installer does not help with these.
const withoutInstaller = ['compose_changed', 'several_containers', 'database_unavailable', 'interrupted', 'interrupted_before_activation', 'interrupted_during_activation']

function UpdateJobStatus({ job, reconnecting, updateAvailable }: { job: AdminUpdateJob; reconnecting: boolean; updateAvailable: boolean }) {
  const active = !terminalStates.has(job.status)
  if (job.status === 'recovery_required') {
    return (
      <Alert variant="destructive">
        <CircleAlertIcon aria-hidden="true" />
        <AlertTitle>{en.admin.recoveryRequired}</AlertTitle>
        <AlertDescription>{en.admin.recoveryRequiredDescription}</AlertDescription>
      </Alert>
    )
  }
  if (job.status === 'failed') {
    const installer = updateAvailable && job.deployment_mode === 'docker' && !withoutInstaller.includes(job.error_code ?? '')
    return (
      <Alert variant="destructive">
        <CircleAlertIcon aria-hidden="true" />
        <AlertTitle>{en.admin.updateFailed}</AlertTitle>
        <AlertDescription>
          <p>{[en.admin.updateFailedDescription, failureReason(job.error_code)].filter(Boolean).join(' ')}</p>
          {installer ? (
            <>
              <p id="update-installer">{en.admin.updateWithInstaller}</p>
              <pre dir="ltr" className="max-w-full rounded-lg bg-muted p-3 text-xs break-all whitespace-pre-wrap text-foreground select-all" tabIndex={0} aria-labelledby="update-installer"><code>{installerCommand}</code></pre>
            </>
          ) : null}
        </AlertDescription>
      </Alert>
    )
  }
  return (
    <Card role="status" aria-label={en.admin.updateProgress} aria-live={active ? 'polite' : 'off'}>
      <CardHeader>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <CardTitle>{active ? en.admin.updateInProgress : en.admin.updateComplete}</CardTitle>
          <Badge variant={active ? 'secondary' : 'outline'}>
            {active ? <LoaderCircleIcon aria-hidden="true" /> : null}
            {en.admin.updateStages[job.status]}
          </Badge>
        </div>
        <CardDescription>{active ? en.admin.updateInProgressDescription : en.admin.updateCompleteDescription}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-6">
        {active ? <UpdateProgress job={job} reconnecting={reconnecting} /> : null}
        <dl className="grid gap-x-6 gap-y-4 sm:grid-cols-2">
          <div className="flex min-w-0 flex-col gap-1"><dt className="text-sm text-muted-foreground">{en.admin.targetVersion}</dt><VersionValue value={job.target_version} /></div>
          <div className="flex min-w-0 flex-col gap-1"><dt className="text-sm text-muted-foreground">{en.admin.installationType}</dt><VersionValue value={deploymentLabel(job.deployment_mode)} /></div>
          <div className="flex min-w-0 flex-col gap-1"><dt className="text-sm text-muted-foreground">{en.admin.updateStarted}</dt><VersionValue value={formatDate(job.created_at)} /></div>
          <div className="flex min-w-0 flex-col gap-1"><dt className="text-sm text-muted-foreground">{en.admin.lastChange}</dt><VersionValue value={formatDate(job.updated_at)} /></div>
        </dl>
      </CardContent>
    </Card>
  )
}

function ApplyUpdateDialog({ targetVersion, totpEnabled }: { targetVersion: string; totpEnabled: boolean }) {
  const apply = useApplyUpdate()
  const [open, setOpen] = useState(false)
  const [password, setPassword] = useState('')
  const [idempotencyKey, setIdempotencyKey] = useState('')
  const confirmed = password.length > 0

  function changeOpen(next: boolean) {
    setOpen(next)
    if (next) {
      setIdempotencyKey(newIdempotencyKey())
      return
    }
    setPassword('')
    setIdempotencyKey('')
    apply.reset()
  }

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!confirmed || !idempotencyKey) return
    apply.mutate({
      target_version: targetVersion,
      idempotency_key: idempotencyKey,
      password,
      ...(totpEnabled ? { totp_code: secondFactorCode(event.currentTarget) } : {}),
    }, { onSuccess: () => changeOpen(false) })
  }

  return (
    <Dialog open={open} onOpenChange={changeOpen}>
      <DialogTrigger asChild>
        <Button><RefreshCwIcon data-icon="inline-start" aria-hidden="true" />{en.admin.updateTo.replace('{version}', targetVersion)}</Button>
      </DialogTrigger>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{en.admin.confirmUpdateTitle.replace('{version}', targetVersion)}</DialogTitle>
          <DialogDescription>{en.admin.confirmUpdateDescription}</DialogDescription>
        </DialogHeader>
        <Alert>
          <InfoIcon aria-hidden="true" />
          <AlertTitle>{en.admin.backupBeforeUpdate}</AlertTitle>
          <AlertDescription>{en.admin.backupBeforeUpdateDescription}</AlertDescription>
        </Alert>
        <Alert>
          <WifiOffIcon aria-hidden="true" />
          <AlertTitle>{en.admin.offlineWarningTitle}</AlertTitle>
          <AlertDescription>{en.admin.offlineWarningDescription}</AlertDescription>
        </Alert>
        <form className="flex flex-col gap-4" onSubmit={submit}>
          <FieldGroup>
            <Field data-invalid={apply.isError ? true : undefined}>
              <FieldLabel htmlFor="update-password">{en.admin.currentPassword}</FieldLabel>
              <Input id="update-password" type="password" autoComplete="current-password" value={password} aria-invalid={apply.isError ? true : undefined} onChange={(event) => setPassword(event.currentTarget.value)} required />
            </Field>
            {totpEnabled ? <SecondFactorField onSwitch={() => { if (apply.isError) apply.reset() }} /> : null}
            {apply.error ? <FieldError>{apply.error.message}</FieldError> : null}
          </FieldGroup>
          <DialogFooter>
            <DialogClose asChild><Button type="button" variant="outline">{en.admin.cancel}</Button></DialogClose>
            <Button type="submit" disabled={!confirmed || apply.isPending}>
              {apply.isPending ? <LoaderCircleIcon data-icon="inline-start" aria-hidden="true" /> : null}
              {apply.isPending ? en.admin.startingUpdate : en.admin.startUpdate}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

export function AdminUpdatePage() {
  const status = useUpdateStatus(true)
  const check = useCheckUpdate()
  const me = useMe()
  const job = status.data?.job
  const activeJob = Boolean(job && !terminalStates.has(job.status))
  // While an update restarts the service, failed status polls are expected, not an error.
  const errors = [activeJob ? undefined : status.error instanceof Error ? status.error.message : status.error, check.error instanceof Error ? check.error.message : undefined, status.data?.check_error]
    .filter((error): error is string => typeof error === 'string' && error.length > 0)
  const needsRecovery = job?.status === 'recovery_required' && !runs(status.data?.current_version, job.target_version)
  const canApply = Boolean(status.data?.update_supported && status.data.update_available && status.data.latest_version && !activeJob && !needsRecovery)

  return (
    <AdminPage title={en.admin.update} description={en.admin.updateDescription}>
      {errors.length > 0 ? <Alert variant="destructive"><AlertTitle>{en.admin.updateCheckFailed}</AlertTitle><AlertDescription>{errors.join(' ')}</AlertDescription></Alert> : null}
      {status.isPending ? <div role="status" aria-label={en.admin.loading} className="flex max-w-xl flex-col gap-3"><Skeleton className="h-32 w-full" /><Skeleton className="h-20 w-full" /></div> : null}
      {status.data ? (
        <Card className="max-w-xl">
          <CardHeader>
            <div className="flex flex-wrap items-center justify-between gap-2">
              <CardTitle>{en.admin.versionStatus}</CardTitle>
              {status.data.deployment_mode ? <Badge variant="outline">{deploymentLabel(status.data.deployment_mode)}</Badge> : null}
            </div>
            <CardDescription>{status.data.check_error ? en.admin.updateUnknown : status.data.update_available ? en.admin.newRelease : en.admin.upToDate}</CardDescription>
          </CardHeader>
          <CardContent>
            <dl className="grid gap-x-6 gap-y-4 sm:grid-cols-2">
              <div className="flex min-w-0 flex-col gap-1"><dt className="text-sm text-muted-foreground">{en.admin.currentVersion}</dt><VersionValue value={status.data.current_version} /></div>
              <div className="flex min-w-0 flex-col gap-1"><dt className="text-sm text-muted-foreground">{en.admin.latestVersion}</dt><VersionValue value={status.data.latest_version} /></div>
              <div className="flex min-w-0 flex-col gap-1"><dt className="text-sm text-muted-foreground">{en.admin.published}</dt><VersionValue value={status.data.published_at ? formatDate(status.data.published_at) : null} /></div>
              <div className="flex min-w-0 flex-col gap-1"><dt className="text-sm text-muted-foreground">{en.admin.checked}</dt><VersionValue value={status.data.checked_at ? formatDate(status.data.checked_at) : null} /></div>
            </dl>
          </CardContent>
          <CardFooter className="flex flex-wrap gap-2">
            <Button type="button" variant="outline" disabled={check.isPending} onClick={() => check.mutate()}>
              {check.isPending ? <LoaderCircleIcon data-icon="inline-start" aria-hidden="true" className="animate-spin" /> : <RefreshCwIcon data-icon="inline-start" aria-hidden="true" />}
              {check.isPending ? en.admin.checkingForUpdates : en.admin.checkForUpdates}
            </Button>
            {canApply && status.data.latest_version ? <ApplyUpdateDialog targetVersion={status.data.latest_version} totpEnabled={Boolean(me.data?.user.totp_enabled)} /> : null}
            {status.data.release_url ? <Button asChild variant="outline"><a href={status.data.release_url} target="_blank" rel="noreferrer">{en.admin.viewRelease}<ExternalLinkIcon data-icon="inline-end" aria-hidden="true" /></a></Button> : null}
          </CardFooter>
        </Card>
      ) : null}
      {job && (job.status !== 'recovery_required' || needsRecovery) ? <div className="max-w-xl"><UpdateJobStatus job={job} reconnecting={status.isError} updateAvailable={Boolean(status.data?.update_available)} /></div> : null}
      {status.data ? <UpdateHistory jobs={status.data.history ?? []} /> : null}
      {status.data && !status.data.update_supported ? (
        <Alert role="status" className="max-w-xl"><InfoIcon aria-hidden="true" /><AlertTitle>{en.admin.installUnavailable}</AlertTitle><AlertDescription>{en.admin.installUnavailableDescription}</AlertDescription></Alert>
      ) : null}
    </AdminPage>
  )
}
