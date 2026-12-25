import { useEffect, useState, type FormEvent } from 'react'

import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { LocalTimeInput } from '@/components/LocalTimeInput'
import { browserZone, readLocalTime } from '@/lib/localTime'
import { mainAdmin } from '@/messages/mainAdmin'
import { pagesAdmin } from '@/messages/pagesAdmin'
import { useAdminUsers, useRemoveExemption, useSetExemption, useTwoFactorPolicy, useUpdateTwoFactorPolicy, type AdminTwoFactorPolicy } from './adminApi'
import { AdminPage, ErrorLine, formatDate } from './AdminCommon'

// A function, so the labels are read when rendering, after the translation is applied.
const scopes = (): { value: AdminTwoFactorPolicy['scope']; label: string }[] => [
  { value: 'off', label: mainAdmin.scopeOff },
  { value: 'instance_admins', label: mainAdmin.scopeAdmins },
  { value: 'owners_admins', label: mainAdmin.scopeOwners },
  { value: 'everyone', label: mainAdmin.scopeEveryone },
]

function PolicyForm() {
  const policy = useTwoFactorPolicy()
  const save = useUpdateTwoFactorPolicy()
  const [scope, setScope] = useState<AdminTwoFactorPolicy['scope']>('off')
  const [grace, setGrace] = useState('7')
  useEffect(() => {
    if (policy.data) {
      setScope(policy.data.scope)
      setGrace(String(policy.data.grace_days))
    }
  }, [policy.data])
  const submit = (event: FormEvent) => {
    event.preventDefault()
    save.mutate({ scope, grace_days: Math.min(30, Math.max(0, Number(grace) || 0)) })
  }
  return (
    <form onSubmit={submit} className="flex max-w-xl flex-col gap-4 rounded-lg bg-card p-4" aria-labelledby="admin-policy-title">
      <h2 id="admin-policy-title" className="text-lg font-semibold">{mainAdmin.policyTitle}</h2>
      <ErrorLine error={policy.error ?? save.error} />
      <fieldset className="flex flex-col gap-1">
        <legend className="mb-1 text-sm font-medium">{mainAdmin.policyScope}</legend>
        {scopes().map((item) => (
          <label key={item.value} className="flex max-sm:min-h-11 items-center gap-3 text-sm">
            <input type="radio" name="two-factor-scope" className="size-5" value={item.value} checked={scope === item.value} onChange={() => setScope(item.value)} />
            {item.label}
          </label>
        ))}
      </fieldset>
      <label className="flex max-w-40 flex-col gap-1 text-sm font-medium">
        {mainAdmin.graceDays}
        <Input type="number" min={0} max={30} value={grace} onChange={(event) => setGrace(event.target.value)} />
      </label>
      <p className="text-sm text-muted-foreground">{mainAdmin.policyHelp}</p>
      <div className="flex items-center gap-3">
        <Button type="submit" className="max-sm:min-h-11" disabled={save.isPending || policy.isPending}>{mainAdmin.savePolicy}</Button>
        {save.isSuccess ? <span role="status" className="text-sm text-muted-foreground">{mainAdmin.saved}</span> : null}
      </div>
    </form>
  )
}

function ExemptionForm() {
  const users = useAdminUsers('')
  const grant = useSetExemption()
  const remove = useRemoveExemption()
  const [userId, setUserId] = useState('')
  const [reason, setReason] = useState('')
  const [expires, setExpires] = useState('')
  const submit = (event: FormEvent) => {
    event.preventDefault()
    const end = readLocalTime(expires, browserZone())
    if (!userId || 'error' in end) return
    grant.mutate({ userId: Number(userId), exemption: { reason: reason.trim(), expires_at: end.iso ?? undefined } })
  }
  return (
    <form onSubmit={submit} className="flex max-w-xl flex-col gap-4 rounded-lg bg-card p-4" aria-labelledby="admin-exemption-title">
      <h2 id="admin-exemption-title" className="text-lg font-semibold">{mainAdmin.exemptionTitle}</h2>
      <ErrorLine error={grant.error ?? remove.error} />
      <label className="flex flex-col gap-1 text-sm font-medium">
        {mainAdmin.exemptionUser}
        <select className="max-sm:min-h-11  rounded-lg border-input bg-background px-3" value={userId} onChange={(event) => setUserId(event.target.value)}>
          <option value="">{pagesAdmin.security.chooseUser}</option>
          {users.data?.data.map((user) => <option key={user.id} value={user.id}>{user.email}</option>)}
        </select>
      </label>
      <label className="flex flex-col gap-1 text-sm font-medium">
        {mainAdmin.exemptionReason}
        <Input required maxLength={500} value={reason} onChange={(event) => setReason(event.target.value)} />
      </label>
      <div className="flex max-w-xs flex-col gap-1">
        <label className="text-sm font-medium" htmlFor="exemption-expires">{mainAdmin.exemptionExpires}</label>
        <LocalTimeInput id="exemption-expires" value={expires} zone={browserZone()} onChange={setExpires} />
      </div>
      <div className="flex flex-wrap items-center gap-2">
        <Button type="submit" className="max-sm:min-h-11" disabled={!userId || !reason.trim() || grant.isPending}>{mainAdmin.grantExemption}</Button>
        <Button type="button" variant="outline" className="max-sm:min-h-11" disabled={!userId || remove.isPending} onClick={() => remove.mutate(Number(userId))}>{mainAdmin.removeExemption}</Button>
        {grant.isSuccess || remove.isSuccess ? <span role="status" className="text-sm text-muted-foreground">{mainAdmin.saved}</span> : null}
      </div>
    </form>
  )
}

export function AdminSecurityPage() {
  return (
    <AdminPage title={mainAdmin.security}>
      <PolicyForm />
      <ExemptionForm />
    </AdminPage>
  )
}
