import { useState, type FormEvent } from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import { toast } from 'sonner'

import { NoPasswordNotice, useProof } from '@/components/NoPasswordNotice'
import { SecondFactorField, secondFactorCode } from '@/components/SecondFactorField'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from '@/components/ui/card'
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from '@/components/ui/dialog'
import { Field, FieldError, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { deleteOrganization, getDeletedSites, type DeletionResult, type SensitiveAction } from './api'
import { activeLocale } from '@/lib/i18n/intl'
import { useReauth } from '@/lib/useReauth'
import { pagesReportLifecycle } from '@/messages/pagesReportLifecycle'

function localDate(value: string): string {
  return new Intl.DateTimeFormat(activeLocale(), { dateStyle: 'medium' }).format(new Date(value))
}

export function DeleteOrgDialog({
  orgId,
  orgName,
  hasNonDemoSites,
  totpEnabled,
  remove = deleteOrganization,
  loadDeletedSites = getDeletedSites,
  navigate,
}: {
  orgId: number
  orgName: string
  hasNonDemoSites: boolean
  totpEnabled: boolean
  remove?: (orgId: number, body: SensitiveAction) => Promise<DeletionResult>
  loadDeletedSites?: typeof getDeletedSites
  navigate: (path: '/app' | '/app/account') => void
}) {
  const [open, setOpen] = useState(false)
  const proof = useProof()
  const hasPassword = proof === 'password'
  const { withReauth, reauthDialog } = useReauth()
  // A project that was deleted before and can still be restored gives the organization the waiting time too.
  const deletedSites = useQuery({
    queryKey: ['lifecycle', 'deleted-sites', orgId, 'delete-organization'],
    queryFn: () => loadDeletedSites(orgId),
    enabled: !hasNonDemoSites,
  })
  const restorable = hasNonDemoSites || Boolean(deletedSites.data?.length)
  // While the list loads, and if it cannot be loaded, the text covers both cases.
  const known = restorable || deletedSites.data !== undefined
  const text = pagesReportLifecycle.deleteOrg
  const mutation = useMutation({
    mutationFn: (body: SensitiveAction) => withReauth(() => remove(orgId, body)),
    onSuccess: (result) => {
      setOpen(false)
      if (result.scheduled && result.purge_at) {
        toast.success(pagesReportLifecycle.deleteOrg.scheduled(localDate(result.purge_at)))
        navigate('/app/account')
        return
      }
      navigate('/app')
    },
  })

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const data = new FormData(event.currentTarget)
    const code = secondFactorCode(event.currentTarget)
    mutation.mutate({
      password: String(data.get('password') ?? ''),
      ...(code ? { totp_code: code } : {}),
    })
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>{pagesReportLifecycle.deleteOrg.title}</CardTitle>
        <CardDescription>{pagesReportLifecycle.deleteOrg.description}</CardDescription>
      </CardHeader>
      <CardContent>
        <p className="text-sm font-medium">{orgName}</p>
      </CardContent>
      <CardFooter>
        <Dialog open={open} onOpenChange={(next) => { setOpen(next); if (!next) mutation.reset() }}>
          <DialogTrigger asChild><Button variant="destructive">{pagesReportLifecycle.deleteOrg.trigger}</Button></DialogTrigger>
          <DialogContent>
            <DialogHeader>
              <DialogTitle>{pagesReportLifecycle.deleteOrg.dialogTitle(orgName)}</DialogTitle>
              <DialogDescription>
                {restorable ? text.bodyRestorable : known ? text.bodyImmediate : text.bodyUnknown}
              </DialogDescription>
            </DialogHeader>
            <form className="flex flex-col gap-4" onSubmit={submit}>
              <FieldGroup>
                {hasPassword ? <Field>
                  <FieldLabel htmlFor="delete-organization-password">{pagesReportLifecycle.deleteOrg.password}</FieldLabel>
                  <Input id="delete-organization-password" name="password" type="password" autoComplete="current-password" required />
                </Field> : proof === 'none' ? <NoPasswordNotice /> : null}
                {hasPassword && totpEnabled ? <SecondFactorField onSwitch={() => { if (mutation.isError) mutation.reset() }} /> : null}
                {mutation.error ? <FieldError>{mutation.error.message}</FieldError> : null}
              </FieldGroup>
              <DialogFooter>
                <DialogClose asChild><Button type="button" variant="outline">{pagesReportLifecycle.deleteOrg.cancel}</Button></DialogClose>
                {proof !== 'none' ? <Button type="submit" variant="destructive" disabled={mutation.isPending}>{pagesReportLifecycle.deleteOrg.confirm}</Button> : null}
              </DialogFooter>
            </form>
          </DialogContent>
        </Dialog>
        {reauthDialog}
      </CardFooter>
    </Card>
  )
}
