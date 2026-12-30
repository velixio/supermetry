import { useState } from 'react'

import { ErrorState } from '@/components/ErrorState'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { ApiProblem } from '@/lib/apiProblem'
import { keepFocus } from '@/lib/returnFocus'
import { appsMoreIssues as t } from '@/messages/appsMoreIssues'

import { ActionSelect } from '@/components/ActionSelect'
import { useSavedViewMutations, useSavedViews } from './api'
import { parseAppIssuesSearch, type IssueSort } from './search'
import { ConfirmDelete } from './ConfirmDelete'

// An example query and the key of its hint in the catalogue.
const SYNTAX: [string, keyof typeof t.search.syntax][] = [
  ['is:unresolved', 'is'],
  ['assigned:me', 'assigned'],
  ['release:1.4.0', 'release'],
  ['tag:plan:enterprise', 'tag'],
  ['user:4821', 'user'],
  ['kind:crash', 'kind'],
  ['first-seen:-24h', 'seen'],
  ['events:>10', 'counts'],
  ['!is:ignored', 'negate'],
  ['"null pointer"', 'words'],
]

/** Marks the character a syntax error points at. */
export function ErrorPointer({ text, position, message }: { text: string; position: number; message: string }) {
  const chars = Array.from(text)
  const at = Math.min(Math.max(position, 0), chars.length)
  return (
    <div role="alert" className="text-sm text-destructive">
      <p>{message}</p>
      <p aria-hidden="true" className="font-mono text-xs">
        {chars.slice(0, at).join('')}<mark className="rounded bg-destructive/20 px-0.5 text-destructive">{chars[at] ?? '␣'}</mark>{chars.slice(at + 1).join('')}
      </p>
    </div>
  )
}

/** What went wrong with the search, in the reader's language where the server gave a code. */
function searchMessage(error: Error): string {
  const code = error instanceof ApiProblem ? error.code : undefined
  if (code === 'user_search_forbidden') return t.search.userForbidden
  if (code === 'user_search_anonymous') return t.search.userAnonymous
  return error.message
}

/** The query bar: the search syntax, its inline error, a help list and the saved views menu. */
export function IssueSearchBar({ siteId, sort, value, error, onRetry, canEdit, canSearchUsers, onSubmit }: {
  siteId: number; value: string; error: Error | null; onRetry: () => void; canEdit: boolean; sort: IssueSort; onSubmit: (query: string, sort?: IssueSort) => void
  /** Whether the reader may search by user; the help does not offer it otherwise. */
  canSearchUsers: boolean
}) {
  const [text, setText] = useState(value)
  // The address can change the search too, as with Back. The bar itself stays, so that its controls keep the focus.
  const [shownFor, setShownFor] = useState(value)
  if (shownFor !== value) {
    setShownFor(value)
    setText(value)
  }
  const [help, setHelp] = useState(false)
  const [saving, setSaving] = useState(false)
  const [name, setName] = useState('')
  const [shared, setShared] = useState(false)
  const views = useSavedViews(siteId)
  const { create, remove } = useSavedViewMutations(siteId)
  const list = views.data?.views ?? []
  const current = list.find((view) => view.query === value && (view.sort ?? 'last_seen') === sort && value !== '')
  const problem = error instanceof ApiProblem && error.position !== undefined ? error : null
  return (
    <div className="flex flex-col gap-2">
      <div className="flex flex-wrap items-center gap-2">
        <form role="search" className="flex flex-1 gap-2 max-sm:min-w-0 max-sm:basis-full" onSubmit={(event) => { event.preventDefault(); onSubmit(text.trim()) }}>
          <Input aria-label={t.search.query} aria-invalid={problem ? true : undefined} maxLength={200} className="min-w-0 flex-1 font-mono sm:min-w-64" placeholder="is:unresolved level:fatal release:1.4.0" value={text} onChange={(event) => setText(event.target.value)} />
          <Button type="submit" variant="secondary">{t.search.submit}</Button>
        </form>
        <Button type="button" variant="ghost" size="sm" aria-expanded={help} onClick={() => setHelp(!help)}>{t.search.help}</Button>
        <div className="flex max-w-full min-w-0 items-center gap-2 text-sm">
          <span aria-hidden="true" className="text-muted-foreground">{t.search.views}</span>
          <ActionSelect label={t.search.savedViews} value={current ? String(current.id) : ''} placeholder={list.length === 0 ? t.search.noViews : t.search.chooseView} disabled={list.length === 0}
            options={list.map((view) => ({ value: String(view.id), label: `${view.name}${view.shared ? t.search.sharedSuffix : ''}` }))}
            onChoose={(id) => { const view = list.find((item) => String(item.id) === id); if (view) { setText(view.query); onSubmit(view.query, parseAppIssuesSearch({ sort: view.sort }).sort) } }} />
        </div>
        {current?.mine && canEdit ? (
          <ConfirmDelete variant="ghost" size="sm" label={t.search.deleteView} title={t.search.deleteViewTitle(current.name)} description={current.shared ? t.search.deleteSharedDescription : t.search.deleteOwnDescription}
            pending={remove.isPending} onConfirm={() => remove.mutate(current.id, { onSuccess: () => keepFocus() })} />
        ) : null}
        {canEdit && !saving ? <Button type="button" variant="outline" size="sm" onClick={() => setSaving(true)}>{t.search.saveView}</Button> : null}
      </div>
      {saving ? (
        <form className="flex flex-wrap items-center gap-2" onSubmit={(event) => {
          event.preventDefault()
          create.mutate({ name: name.trim(), query: text.trim(), shared, sort }, { onSuccess: () => { setSaving(false); setName(''); setShared(false) } })
        }}>
          <Input aria-label={t.search.viewName} className="w-56" maxLength={80} placeholder={t.search.viewNamePlaceholder} value={name} onChange={(event) => setName(event.target.value)} />
          <label className="flex items-center gap-1 text-sm"><input type="checkbox" checked={shared} onChange={(event) => setShared(event.target.checked)} /> {t.search.share}</label>
          <Button type="submit" size="sm" disabled={name.trim() === '' || create.isPending}>{t.search.save}</Button>
          <Button type="button" variant="ghost" size="sm" onClick={() => setSaving(false)}>{t.search.cancel}</Button>
          {create.isError ? <span role="alert" className="text-sm text-destructive">{create.error.message}</span> : null}
        </form>
      ) : null}
      {problem ? <ErrorPointer text={value} position={problem.position!} message={problem.message} /> : null}
      {/* Asking again helps only when the search itself is not what was refused. */}
      {error && !problem ? <ErrorState level="page" detail={searchMessage(error)} onRetry={error instanceof ApiProblem && error.status < 500 ? undefined : onRetry} /> : null}
      {help ? (
        <dl className="grid gap-x-4 gap-y-1 rounded-lg bg-muted/40 p-3 text-sm sm:grid-cols-[max-content_1fr]" aria-label={t.search.syntaxLabel}>
          {SYNTAX.filter(([, hint]) => canSearchUsers || hint !== 'user').map(([example, hint]) => (
            <div key={example} className="contents"><dt className="font-mono text-xs">{example}</dt><dd className="text-muted-foreground">{t.search.syntax[hint]}</dd></div>
          ))}
        </dl>
      ) : null}
    </div>
  )
}
