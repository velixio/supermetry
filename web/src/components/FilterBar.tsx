import { useMemo, useState, type FocusEvent, type FormEvent } from 'react'
import { ChevronDownIcon, LayersIcon, PencilIcon, Trash2Icon } from 'lucide-react'

import { Button } from '@/components/ui/button'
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
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { Field, FieldError, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { CohortMenuItems, isCohortFilter, useCohortFilterName } from '@/features/cohorts/FilterBarCohorts'
import { isGoalFilter, namedGoalFilter, useGoalName } from '@/features/goals/goalNames'
import { useDeleteSegment, useSaveSegment, useSegments } from '@/features/segments/api'
import type { Segment } from '@/features/segments/types'
import { useCapability } from '@/lib/authorization'
import { filterText, removeFilterText } from '@/lib/filterText'
import type { Automatic } from '@/features/events/api'
import { cn } from '@/lib/utils'
import { serializeFilters, type Filter } from '@/lib/search'

import { Flag } from './Flag'
import { AddFilterPicker } from './AddFilterPicker'
import { HeaderControlTip, headerIconButton, headerIconLabel } from './HeaderControlTip'
import { ui } from '@/messages/ui'
import { interpolate } from '@/lib/i18n'
import { dataErrors } from '@/messages/dataErrors'
import { shellFilters } from '@/messages/shellFilters'

type FilterBarProps = {
  siteId: number
  orgId?: number
  canEdit: boolean
  filters: Filter[]
  dropped: string[]
  invalidNotice: string
  onApply: (filters: Filter[]) => void
  onRemove: (index: number) => void
  dateRange?: { from: string; to: string }
  automatic?: Automatic
  onAdd?: (filter: Filter) => void
  /** The page shows the active filters and the notice itself (FilterChips, InvalidFilterNotice). */
  controlsOnly?: boolean
  /** False on a page whose reports take no filter by a goal: segments with one cannot be chosen there. */
  goals?: boolean
  cohorts?: boolean
}

function sameFilters(left: Filter[], right: Filter[]): boolean {
  const canonical = (filters: Filter[]) =>
    serializeFilters(
      filters.map((filter) => ({
        ...filter,
        values: filter.dimension === 'region' || filter.dimension === 'city'
          ? filter.values
          : [...filter.values].sort(),
      })),
    ).sort()
  return JSON.stringify(canonical(left)) === JSON.stringify(canonical(right))
}

/** Says that a filter in the address was dropped. */
export function InvalidFilterNotice({ children }: { children: string }) {
  return (
    <p
      aria-live="polite"
      className="fixed inset-e-4 bottom-4 rounded-md border bg-popover px-4 py-3 text-sm text-popover-foreground shadow-md"
      role="status"
    >
      {children}
    </p>
  )
}

/** A country filter shows at most this many flags, so that its text and the sign to remove it always have room. */
const maxFlags = 4

type FilterChipProps = {
  filter: Filter
  text: string
  /** The spoken label, with the whole text. */
  label: string
  onRemove: () => void
  size?: 'sm'
  variant: 'secondary' | 'outline'
  /** The chip stands in a row of controls that scrolls sideways, so the row does not limit its width. */
  inRow?: boolean
}

/** Browsers leave a chip that is partly in sight where it is. Not for the mouse: the chip would move away under it. */
function showWhole({ currentTarget }: FocusEvent<HTMLElement>) {
  if (currentTarget.matches(':focus-visible')) currentTarget.scrollIntoView?.({ block: 'nearest', inline: 'nearest' })
}

/**
 * One active filter; pressing it removes it. It is never wider than the page, or than a part of its row. A longer text is
 * cut off and in the tooltip on wide screens; below 1024px, where a finger cannot open the tooltip, it takes more lines.
 */
export function FilterChip({ filter, text, label, onRemove, size, variant, inRow = false }: FilterChipProps) {
  return (
    <HeaderControlTip label={text}>
      <Button aria-label={label} className={cn('max-[1024px]:h-auto max-[1024px]:min-h-9 max-[1024px]:py-2', inRow ? 'max-w-[min(18rem,80vw)]' : 'max-w-full')} size={size} type="button" variant={variant} onClick={onRemove} onFocus={showWhole}>
        {filter.dimension === 'country' ? (
          <span aria-hidden="true" className="flex shrink-0 items-center gap-1">
            {filter.values.slice(0, maxFlags).map((code) => <Flag key={code} code={code} />)}
          </span>
        ) : null}
        {/* Pixels, as for HEADER_TOOLBAR_MIN_WIDTH: lg grows with the text size of the browser, and the header bar has one line. The filter sheet has room for the whole text. */}
        <span className="min-w-0 text-start wrap-anywhere max-[1024px]:line-clamp-6 max-[1024px]:whitespace-normal max-[1024px]:in-data-[slot=overlay-body]:line-clamp-none min-[1024px]:truncate" data-control-label>{text}</span>
        <span aria-hidden="true" className="shrink-0 text-muted-foreground">×</span>
      </Button>
    </HeaderControlTip>
  )
}

/** The active filters; pressing one removes it. */
export function FilterChips({ siteId, filters, onRemove, inRow }: Pick<FilterBarProps, 'siteId' | 'filters' | 'onRemove'> & Pick<FilterChipProps, 'inRow'>) {
  const t = shellFilters.bar
  const cohortName = useCohortFilterName(siteId, filters)
  const goalName = useGoalName(siteId, filters.some(isGoalFilter))
  return filters.map((filter, index) => {
    const named = namedGoalFilter(filter, goalName)
    const cohort = isCohortFilter(filter) ? { name: cohortName(filter) } : undefined
    return (
      <FilterChip
        key={`${filter.dimension}:${filter.operator}:${filter.values.join(',')}:${index}`}
        filter={filter}
        inRow={inRow}
        label={cohort ? interpolate(t.removeCohortFilter, cohort) : removeFilterText(named)}
        text={cohort ? interpolate(t.cohortFilter, cohort) : filterText(named)}
        variant="secondary"
        onRemove={() => onRemove(index)}
      />
    )
  })
}

export function FilterBar({
  siteId,
  orgId,
  canEdit,
  filters,
  dropped,
  invalidNotice,
  onApply,
  onRemove,
  dateRange,
  automatic,
  onAdd,
  controlsOnly = false,
  goals = true,
  cohorts = true,
}: FilterBarProps) {
  const t = shellFilters.bar
  const segments = useSegments(siteId)
  const canReadProfiles = useCapability('profiles.read')
  const saveSegment = useSaveSegment(siteId)
  const deleteSegment = useDeleteSegment(siteId)
  const [editorOpen, setEditorOpen] = useState(false)
  const [editing, setEditing] = useState<Segment>()
  const [deleting, setDeleting] = useState<Segment>()
  const [name, setName] = useState('')
  const [error, setError] = useState('')
  const activeSegment = useMemo(
    () => segments.data?.find((segment) => sameFilters(filters, segment.filters)),
    [filters, segments.data],
  )

  const openEditor = (segment?: Segment) => {
    setEditing(segment)
    setName(segment?.name ?? '')
    setError('')
    saveSegment.reset()
    setEditorOpen(true)
  }

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    const trimmedName = name.trim()
    const nameLength = Array.from(trimmedName).length
    if (nameLength < 1 || nameLength > 80) {
      setError(ui.segments.nameLength)
      return
    }
    try {
      await saveSegment.mutateAsync({
        id: editing?.id,
        input: { name: trimmedName, filters: editing?.filters ?? filters },
      })
      setEditorOpen(false)
    } catch (caught) {
      setError(caught instanceof Error ? caught.message : ui.segments.saveFailed)
    }
  }

  const confirmDelete = async () => {
    if (!deleting) return
    try {
      await deleteSegment.mutateAsync(deleting.id)
      setDeleting(undefined)
    } catch {
      // The mutation error remains visible in the confirmation dialog.
    }
  }

  return (
    <div className="flex min-w-0 flex-wrap items-center gap-2">
      {dropped.length > 0 && !controlsOnly ? <InvalidFilterNotice>{invalidNotice}</InvalidFilterNotice> : null}
      <DropdownMenu>
        <HeaderControlTip label={activeSegment ? interpolate(t.activeSegment, { name: activeSegment.name }) : t.segments}>
          <DropdownMenuTrigger asChild>
            <Button
              aria-label={activeSegment ? interpolate(t.activeSegment, { name: activeSegment.name }) : t.segments}
              className={cn(activeSegment ? 'bg-accent' : 'text-muted-foreground hover:text-foreground', headerIconButton)}
              type="button"
              size="sm"
              variant="ghost"
            >
              <LayersIcon aria-hidden="true" className="hidden @max-[55rem]/filters:block" />
              <span className={cn('max-w-48 truncate', headerIconLabel)} data-control-label>{activeSegment?.name ?? t.segments}</span>
              <ChevronDownIcon data-icon="inline-end" className={headerIconLabel} />
            </Button>
          </DropdownMenuTrigger>
        </HeaderControlTip>
        <DropdownMenuContent align="start" className="min-w-[min(14rem,var(--radix-dropdown-menu-content-available-width))]">
          <DropdownMenuLabel>{ui.segments.saved}</DropdownMenuLabel>
          <DropdownMenuGroup>
            {segments.data?.map((segment) => {
              const problem = !goals && segment.filters.some(isGoalFilter) ? dataErrors.goalFilter.segment
                : !cohorts && segment.filters.some(isCohortFilter) ? dataErrors.cohortFilter.segment : undefined
              return !problem ? (
                <DropdownMenuItem key={segment.id} onSelect={() => onApply(segment.filters)}>
                  {segment.name}
                </DropdownMenuItem>
              ) : (
                // Not `disabled`, which the keyboard skips: then a screen reader would never say why.
                <DropdownMenuItem key={segment.id} aria-disabled className="flex-col items-start gap-0" onSelect={(event) => event.preventDefault()}>
                  <span className="text-muted-foreground">{segment.name}</span>
                  <span className="max-w-64 text-xs whitespace-normal text-muted-foreground">{problem}</span>
                </DropdownMenuItem>
              )
            })}
            {segments.isPending ? <DropdownMenuItem disabled>{ui.segments.loading}</DropdownMenuItem> : null}
            {segments.data?.length === 0 ? <DropdownMenuItem disabled>{ui.segments.none}</DropdownMenuItem> : null}
            {segments.isError ? (
              <DropdownMenuItem disabled>{segments.error.message}</DropdownMenuItem>
            ) : null}
          </DropdownMenuGroup>
          {canEdit && segments.data && segments.data.length > 0 ? (
            <>
              <DropdownMenuSeparator />
              <DropdownMenuGroup>
                {segments.data.map((segment) => (
                  <DropdownMenuItem key={`rename-${segment.id}`} onSelect={() => openEditor(segment)}>
                    <PencilIcon data-icon="inline-start" />
                    {interpolate(t.renameSegment, { name: segment.name })}
                  </DropdownMenuItem>
                ))}
                {segments.data.map((segment) => (
                  <DropdownMenuItem
                    key={`delete-${segment.id}`}
                    variant="destructive"
                    onSelect={() => setDeleting(segment)}
                  >
                    <Trash2Icon data-icon="inline-start" />
                    {interpolate(t.deleteSegment, { name: segment.name })}
                  </DropdownMenuItem>
                ))}
              </DropdownMenuGroup>
            </>
          ) : null}
          {cohorts && canReadProfiles ? <CohortMenuItems filters={filters} siteId={siteId} onApply={onApply} /> : null}
          <DropdownMenuSeparator />
          <DropdownMenuGroup>
            <DropdownMenuItem disabled={!canEdit || filters.length === 0} onSelect={() => openEditor()}>
              {t.saveAsSegment}
            </DropdownMenuItem>
          </DropdownMenuGroup>
        </DropdownMenuContent>
      </DropdownMenu>
      {dateRange && onAdd && orgId !== undefined ? <AddFilterPicker automatic={automatic} dateRange={dateRange} orgId={orgId} siteId={siteId} onAdd={onAdd} /> : null}
      {controlsOnly ? null : <FilterChips filters={filters} inRow siteId={siteId} onRemove={onRemove} />}
      <Dialog open={editorOpen} onOpenChange={setEditorOpen}>
        <DialogContent>
          <form className="contents" onSubmit={submit}>
            <DialogHeader>
              <DialogTitle>{editing ? ui.segments.rename : ui.segments.save}</DialogTitle>
              <DialogDescription>
                {editing ? ui.segments.renameNote : ui.segments.saveNote}
              </DialogDescription>
            </DialogHeader>
            <FieldGroup>
              <Field data-invalid={Boolean(error || saveSegment.error)}>
                <FieldLabel htmlFor="segment-name">{ui.segments.name}</FieldLabel>
                <Input
                  id="segment-name"
                  aria-invalid={Boolean(error || saveSegment.error)}
                  autoFocus
                  minLength={1}
                  required
                  value={name}
                  onChange={(event) => setName(event.target.value)}
                />
                <FieldError>{error || saveSegment.error?.message}</FieldError>
              </Field>
            </FieldGroup>
            <DialogFooter>
              <DialogClose asChild><Button type="button" variant="outline">{ui.segments.cancel}</Button></DialogClose>
              <Button disabled={saveSegment.isPending} type="submit">
                {saveSegment.isPending ? ui.segments.saving : editing ? ui.segments.rename : ui.segments.save}
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>
      <AlertDialog open={Boolean(deleting)} onOpenChange={(open) => !open && setDeleting(undefined)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{ui.segments.deleteTitle}</AlertDialogTitle>
            <AlertDialogDescription>{ui.segments.deleteBody(deleting?.name ?? '')}</AlertDialogDescription>
          </AlertDialogHeader>
          {deleteSegment.isError ? <p role="alert">{deleteSegment.error.message}</p> : null}
          <AlertDialogFooter>
            <AlertDialogCancel>{ui.segments.cancel}</AlertDialogCancel>
            <AlertDialogAction
              disabled={deleteSegment.isPending}
              variant="destructive"
              onClick={(event) => {
                event.preventDefault()
                void confirmDelete()
              }}
            >
              {deleteSegment.isPending ? ui.segments.deleting : ui.segments.delete}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  )
}
