import { useState, type FormEvent } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { toast } from 'sonner'

import type { Role } from '@/components/Sidebar'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from '@/components/ui/card'
import { Field, FieldError, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { renameOrganization, type Organization } from './api'
import { pagesReportLifecycle } from '@/messages/pagesReportLifecycle'

const controlCharacters = /[\u0000-\u001f\u007f]/

function validateName(value: string): string | undefined {
  if (!value.trim()) return pagesReportLifecycle.orgName.errors.empty
  if ([...value.trim()].length > 100) return pagesReportLifecycle.orgName.errors.tooLong
  if (controlCharacters.test(value)) return pagesReportLifecycle.orgName.errors.controlCharacters
  return undefined
}

function renameError(error: unknown): string {
  if (error instanceof Error && error.message === 'invalid_name') return pagesReportLifecycle.orgName.errors.invalid
  return pagesReportLifecycle.orgName.errors.failed
}

export function OrgNameForm({
  orgId,
  name,
  role,
  rename = renameOrganization,
}: {
  orgId: number
  name: string
  role: Role
  rename?: (orgId: number, name: string) => Promise<Organization>
}) {
  const queryClient = useQueryClient()
  const [value, setValue] = useState(name)
  const [error, setError] = useState<string>()
  const mutation = useMutation({
    mutationFn: (nextName: string) => rename(orgId, nextName),
    onSuccess: async () => {
      toast.success(pagesReportLifecycle.orgName.renamed)
      await queryClient.invalidateQueries({ queryKey: ['me'] })
    },
  })
  const canRename = role === 'owner' || role === 'admin'

  if (!canRename) {
    return (
      <Card>
        <CardHeader>
          <CardTitle>{pagesReportLifecycle.orgName.title}</CardTitle>
          <CardDescription>{pagesReportLifecycle.orgName.readOnlyDescription}</CardDescription>
        </CardHeader>
        <CardContent><p className="text-sm font-medium">{name}</p></CardContent>
      </Card>
    )
  }

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const validation = validateName(value)
    setError(validation)
    if (validation) return
    mutation.mutate(value.trim(), {
      onError: (reason) => setError(renameError(reason)),
    })
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>{pagesReportLifecycle.orgName.title}</CardTitle>
        <CardDescription>{pagesReportLifecycle.orgName.description}</CardDescription>
      </CardHeader>
      <form onSubmit={submit}>
        <CardContent>
          <FieldGroup>
            <Field data-invalid={Boolean(error)}>
              <FieldLabel htmlFor="organization-name">{pagesReportLifecycle.orgName.label}</FieldLabel>
              <Input
                id="organization-name"
                value={value}
                aria-invalid={Boolean(error)}
                onChange={(event) => {
                  setValue(event.target.value)
                  setError(undefined)
                }}
              />
              {error ? <FieldError>{error}</FieldError> : null}
            </Field>
          </FieldGroup>
        </CardContent>
        <CardFooter className="pt-4">
          <Button disabled={mutation.isPending || value.trim() === name}>{pagesReportLifecycle.orgName.save}</Button>
        </CardFooter>
      </form>
    </Card>
  )
}
