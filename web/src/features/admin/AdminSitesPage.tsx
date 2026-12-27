import { useState } from 'react'

import {
  AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent,
  AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { Button } from '@/components/ui/button'
import { retentionLabel } from '@/features/sites/SiteForm'
import { mustConfirmRemoval, PointList } from '@/features/settings/DetailRetentionSettings'
import { removalPoints } from '@/features/settings/detailRemoval'
import { isReauthRequired } from '@/lib/reauth'
import { useReauth } from '@/lib/useReauth'
import { useMe } from '@/lib/me'
import { detailRetention } from '@/messages/detailRetention'
import { lowersRetention, retentionOptions, retentionPolicy, useInstanceConfig, type RetentionPolicy } from '@/lib/instanceConfig'
import { nativeSelectClass } from '@/lib/nativeSelect'
import { useLoadMore } from '@/lib/useLoadMore'
import { mainAdmin } from '@/messages/mainAdmin'
import { pagesAdmin } from '@/messages/pagesAdmin'
import { uiFlows } from '@/messages/uiFlows'
import { useAdminSites, type AdminSort, useSetAdminSiteRetention, type AdminSite } from './adminApi'
import { AdminPage, ErrorLine, LoadMore, SearchForm, SortHeader, useAdminSort, cellClass, formatDate, rowFocusClass, tableClass, useAdminSearch } from './AdminCommon'
import { StorageUsage } from './StorageUsage'

type Question = { value: number; days: number; retention: AdminSite['detail_retention']; changed: boolean }

function RetentionCell({ site, policy, reload, onSaved }: { site: AdminSite; policy: RetentionPolicy; reload: (id: number) => Promise<AdminSite | undefined>; onSaved: (name: string) => void }) {
  const [picked, setPicked] = useState<number>()
  const value = picked ?? site.retention_days
  const [confirming, setConfirming] = useState(false)
  // What the dialog says. The confirmation is for this, also if the list has a newer state by then.
  const [asked, setAsked] = useState<Question>({ value, days: site.retention_days, retention: site.detail_retention, changed: false })
  // Another question is another dialog, which begins at its top: on a phone the person has scrolled down to the button.
  const [asks, setAsks] = useState(0)
  const [changed, setChanged] = useState(false)
  const { withReauth, reauthDialog } = useReauth(undefined, { requireTotp: useMe().data?.user.totp_enabled })
  const save = useSetAdminSiteRetention(withReauth, async (problem, { retentionDays }) => {
    if (!mustConfirmRemoval(problem)) return
    // Somebody has changed the project since the list was loaded: ask with what the change means now.
    const now = await reload(site.id)
    if (!now) return
    setChanged(true)
    if (lowersRetention(now.retention_days, retentionDays)) ask(now, retentionDays, true)
    else setConfirming(false)
  })
  const ask = (state: AdminSite, value: number, changed = false) => {
    setAsked({ value, days: state.retention_days, retention: state.detail_retention, changed })
    setAsks((count) => count + 1)
    setConfirming(true)
  }
  const removesDetails = asked.retention === 'totals'
  const id = `admin-retention-${site.id}`
  const error = save.error && !isReauthRequired(save.error) && !(changed && mustConfirmRemoval(save.error)) ? save.error : null
  const submit = (question?: Question) => {
    setChanged(false)
    save.mutate({ id: site.id, retentionDays: value, ...(question?.retention === 'totals' ? { seen: { seen_retention_days: question.days, seen_detail_retention: question.retention } } : {}) }, {
      onSuccess: () => { setConfirming(false); setPicked(undefined); onSaved(site.name) },
    })
  }
  const start = () => {
    save.reset()
    setChanged(false)
    if (lowersRetention(site.retention_days, value)) ask(site, value)
    else submit()
  }
  const changedNote = detailRetention.changedMeanwhile(retentionLabel(confirming ? asked.days : site.retention_days))
  return (
    <div className="flex min-w-48 flex-col gap-1">
      <div className="flex items-center gap-2">
        <label htmlFor={id} className="sr-only">{uiFlows.admin.retentionFor(site.name)}</label>
        <select id={id} className={`${nativeSelectClass} max-sm:min-h-11 w-auto`} value={value} disabled={save.isPending} onChange={(event) => { save.reset(); setChanged(false); setPicked(Number(event.target.value)) }}>
          {retentionOptions(policy, site.retention_days).map((days) => <option key={days} value={days}>{retentionLabel(days)}</option>)}
        </select>
        {value !== site.retention_days ? (
          <Button type="button" size="sm" className="max-sm:min-h-11" disabled={save.isPending}
            aria-label={pagesAdmin.sites.saveRetentionFor(site.name)}
            onClick={start}>
            {save.isPending ? uiFlows.common.saving : uiFlows.admin.saveRetention}
          </Button>
        ) : null}
      </div>
      <p className="text-xs text-muted-foreground">{site.detail_retention === 'totals' ? detailRetention.adminTotals : detailRetention.adminKeep}</p>
      {error && !confirming ? <ErrorLine error={error} /> : null}
      {changed && !confirming && !save.isPending ? <p role="alert" className="text-xs">{changedNote}</p> : null}
      <AlertDialog open={confirming} onOpenChange={(open) => { if (!open && !save.isPending) setConfirming(false) }}>
        <AlertDialogContent key={asks}>
          <AlertDialogHeader>
            <AlertDialogTitle>{uiFlows.site.lowerTitle(asked.value)}</AlertDialogTitle>
            {removesDetails
              ? <><p className="text-sm font-medium wrap-anywhere">{site.name}</p><AlertDialogDescription asChild><PointList points={[...(asked.changed ? [changedNote] : []), detailRetention.confirm.shorten(asked.value), ...removalPoints(asked.value)]} /></AlertDialogDescription></>
              : <AlertDialogDescription>{asked.changed ? `${changedNote} ` : ''}{pagesAdmin.sites.lowerBodyFor(site.name, uiFlows.site.lowerBody(asked.value))}</AlertDialogDescription>}
          </AlertDialogHeader>
          <ErrorLine error={error} />
          <AlertDialogFooter>
            <AlertDialogCancel disabled={save.isPending}>{uiFlows.common.cancel}</AlertDialogCancel>
            <AlertDialogAction variant="destructive" disabled={save.isPending} onClick={(event) => { event.preventDefault(); submit(asked) }}>
              {save.isPending ? uiFlows.common.saving : uiFlows.site.lowerConfirm}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
      {reauthDialog}
    </div>
  )
}

export function AdminSitesPage({ search: urlSearch, onSearch, sort: urlSort, onSort }: { search?: string; onSearch?: (value: string) => void; sort?: AdminSort; onSort?: (sort: AdminSort) => void } = {}) {
  const [search, setSearch] = useAdminSearch(urlSearch, onSearch)
  const [sort, setSort] = useAdminSort(urlSort, onSort)
  const sites = useAdminSites(search, sort)
  const { list, loadMore, loadMoreError, listError } = useLoadMore<HTMLTableSectionElement>(sites, sites.data?.data.length ?? 0, JSON.stringify([search, sort]))
  const config = useInstanceConfig()
  const policy = retentionPolicy(config.data)
  const [notice, setNotice] = useState('')
  const reload = async (id: number) => {
    const { data, isError } = await sites.refetch()
    return isError ? undefined : data?.data.find((site) => site.id === id)
  }
  return (
    <AdminPage title={mainAdmin.sites}>
      <SearchForm onSearch={setSearch} initial={search} />
      <ErrorLine error={listError} />
      {notice ? <p role="status" className="text-sm text-muted-foreground">{notice}</p> : null}
      {sites.isPending ? <p role="status" className="text-sm text-muted-foreground">{mainAdmin.loading}</p> : null}
      {sites.data && sites.data.data.length === 0 ? <p className="text-sm text-muted-foreground">{mainAdmin.empty}</p> : null}
      {sites.data && sites.data.data.length > 0 ? (
        <div className="relative overflow-x-auto rounded-lg" tabIndex={0}>
          <table className={tableClass}>
            <caption className="sr-only">{mainAdmin.sites}</caption>
            <thead className="bg-muted/40 text-xs uppercase text-muted-foreground">
              <tr>
                <SortHeader field="name" label={pagesAdmin.sites.columns.project} sort={sort} onSort={setSort} /><th scope="col" className={cellClass}>{pagesAdmin.sites.columns.organization}</th>
                <th scope="col" className={cellClass}>{mainAdmin.usage}</th><SortHeader field="storage" label={uiFlows.admin.storage} sort={sort} onSort={setSort} /><th scope="col" className={cellClass}>{mainAdmin.lastEvent}</th><th scope="col" className={cellClass}>{mainAdmin.retention}</th>
              </tr>
            </thead>
            <tbody ref={list}>
              {sites.data.data.map((site) => (
                <tr key={site.id} tabIndex={-1} className={rowFocusClass}>
                  <td className={cellClass}><div className="font-medium">{site.name}</div><div className="text-muted-foreground">{site.public_id}</div></td>
                  <td className={cellClass}>{site.organization}</td>
                  <td className={cellClass}>{site.pageviews.toLocaleString()}</td>
                  <td className={cellClass}><StorageUsage name={site.name} storage={site.storage} /></td>
                  <td className={cellClass}>{formatDate(site.last_event_at, uiFlows.admin.noEventsYet)}</td>
                  <td className={cellClass}><RetentionCell site={site} policy={policy} reload={reload} onSaved={(name) => setNotice(uiFlows.admin.retentionSaved(name))} /></td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : null}
      <LoadMore query={sites} loadMore={loadMore} error={loadMoreError} />
    </AdminPage>
  )
}
