import { Trash2Icon } from 'lucide-react'
import { useState, type FormEvent } from 'react'

import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { LocalTimeInput } from '@/components/LocalTimeInput'
import { TimesIn } from '@/components/TimesIn'
import { fmt, knownZone } from '@/lib/format'
import { browserZone, readLocalTime, toLocalInput } from '@/lib/localTime'
import { mainGithubStars } from '@/messages/mainGithubStars'
import { ErrorLine } from '@/features/admin/AdminCommon'
import { useAddStarsAnnotation, useDeleteStarsAnnotation, type StarsAnnotation } from './githubStarsApi'
import { useStarsOrg } from './starsOrg'

export function StarsAnnotations({ repoId, timeZone, annotations }: {
  repoId: number
  /** Zone of the repository, as in the chart. */
  timeZone: string
  annotations: StarsAnnotation[]
}) {
  const { canManage } = useStarsOrg()
  const add = useAddStarsAnnotation(repoId)
  const remove = useDeleteStarsAnnotation(repoId)
  const [label, setLabel] = useState('')
  const [at, setAt] = useState(() => toLocalInput(new Date().toISOString(), timeZone))
  const submit = (event: FormEvent) => {
    event.preventDefault()
    const time = readLocalTime(at, timeZone)
    if (!label.trim() || 'error' in time || !time.iso) return
    add.mutate({ at: time.iso, label: label.trim() }, { onSuccess: () => setLabel('') })
  }
  return (
    <section aria-labelledby="stars-annotations" className="flex min-w-0 flex-col gap-3">
      <h2 id="stars-annotations" className="text-base font-semibold">{mainGithubStars.annotations}</h2>
      {knownZone(timeZone) === browserZone() ? null : <TimesIn timeZone={timeZone} />}
      {canManage ? <form className="flex flex-wrap items-end gap-2" onSubmit={submit}>
        <label className="flex min-w-0 flex-1 basis-48 flex-col gap-1 text-sm font-medium">
          {mainGithubStars.annotationLabel}
          <Input className="max-sm:min-h-11" value={label} maxLength={200} required onChange={(event) => setLabel(event.target.value)} />
        </label>
        <div className="flex min-w-0 flex-1 basis-48 flex-col gap-1">
          <label className="text-sm font-medium" htmlFor="stars-annotation-at">{mainGithubStars.annotationAt}</label>
          <LocalTimeInput id="stars-annotation-at" className="max-sm:min-h-11" value={at} zone={timeZone} required onChange={setAt} />
        </div>
        <Button type="submit" className="max-sm:min-h-11" disabled={add.isPending || !label.trim()}>
          {add.isPending ? mainGithubStars.annotationAdding : mainGithubStars.annotationAdd}
        </Button>
      </form> : null}
      <ErrorLine error={add.error ?? remove.error} />
      {annotations.length === 0 ? <p className="text-sm text-muted-foreground">{mainGithubStars.annotationsEmpty}</p> : (
        <ul className="flex flex-col">
          {annotations.map((annotation) => (
            <li key={annotation.id} className="flex items-center justify-between gap-3 px-3 py-1">
              <span className="min-w-0 break-words text-sm"><strong className="font-medium">{annotation.label}</strong> <span className="text-muted-foreground">{fmt.dateTime(annotation.at, timeZone)}</span></span>
              {canManage ? <Button type="button" variant="ghost" size="icon" className="max-sm:size-11 shrink-0" disabled={remove.isPending}
                aria-label={mainGithubStars.annotationDelete(annotation.label)} onClick={() => remove.mutate(annotation.id)}>
                <Trash2Icon aria-hidden="true" />
              </Button> : null}
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}
