import { useState } from 'react'

import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import type { Period } from '@/lib/search'
import { appsCore } from '@/messages/appsCore'

import { useAppReleases } from './api'
import { appPeriods, APP_PLATFORMS, APP_PROCESSES, type AppSearch } from './search'

const ALL = '__all__'

/** Period, release, environment and platform filters (and, where `showProcess` is set, the Electron process) shared by every app page; state lives in the URL. */
export function AppFilters<T extends AppSearch>({ siteId, timezone, search, onSearch, hidePlatform = false, showProcess = false }: { siteId: number; timezone: string; search: T; onSearch: (next: T) => void; hidePlatform?: boolean; showProcess?: boolean }) {
  const t = appsCore.filters
  // Release options come from the unfiltered releases list for the same period. It is asked for when somebody goes to the menu,
  // so that it does not compete with the page's own reports.
  const [releasesFor, setReleasesFor] = useState<Period>()
  const releases = useAppReleases(siteId, { period: search.period }, timezone, { enabled: releasesFor === search.period })
  const wantReleases = () => {
    setReleasesFor(search.period)
    if (releases.isError) void releases.refetch()
  }
  const [environment, setEnvironment] = useState(search.environment ?? '')
  // The field follows the address, which Back and Forward also change.
  const [seenEnvironment, setSeenEnvironment] = useState(search.environment)
  if (seenEnvironment !== search.environment) {
    setSeenEnvironment(search.environment)
    setEnvironment(search.environment ?? '')
  }
  const set = (patch: Partial<AppSearch>) => onSearch({ ...search, ...patch })
  const commitEnvironment = () => { if ((search.environment ?? '') !== environment.trim()) set({ environment: environment.trim() || undefined }) }
  const releaseOptions = releases.data?.releases.map((item) => item.release) ?? []
  if (search.release && !releaseOptions.includes(search.release)) releaseOptions.unshift(search.release)
  return (
    <div data-wrap-actions className="flex flex-wrap gap-2 max-lg:max-w-full max-lg:*:max-w-full">
      <Select value={search.period} onValueChange={(value) => set({ period: value as Period })}>
        <SelectTrigger aria-label={t.period}><SelectValue /></SelectTrigger>
        <SelectContent>{appPeriods().map(([value, label]) => <SelectItem key={value} value={value}>{label}</SelectItem>)}</SelectContent>
      </Select>
      <Select value={search.release ?? ALL} onOpenChange={wantReleases} onValueChange={(value) => set({ release: value === ALL ? undefined : value })}>
        <SelectTrigger className="max-w-[min(15rem,calc(100vw-2rem))]" aria-label={t.release} onFocus={wantReleases} onPointerEnter={wantReleases}><SelectValue /></SelectTrigger>
        <SelectContent position="popper" collisionPadding={8} className="max-w-[min(32rem,calc(100vw-1rem))]"><SelectItem value={ALL}>{t.allReleases}</SelectItem>{releaseOptions.map((value) => <SelectItem key={value} value={value} className="wrap-anywhere">{value}</SelectItem>)}</SelectContent>
      </Select>
      {hidePlatform ? null : <Select value={search.platform ?? ALL} onValueChange={(value) => set({ platform: value === ALL ? undefined : value })}>
        <SelectTrigger aria-label={t.platform}><SelectValue /></SelectTrigger>
        <SelectContent><SelectItem value={ALL}>{t.allPlatforms}</SelectItem>{APP_PLATFORMS.map((value) => <SelectItem key={value} value={value}>{value}</SelectItem>)}</SelectContent>
      </Select>}
      {showProcess ? <Select value={search.process ?? ALL} onValueChange={(value) => set({ process: value === ALL ? undefined : value })}>
        <SelectTrigger aria-label={t.process}><SelectValue /></SelectTrigger>
        <SelectContent><SelectItem value={ALL}>{t.allProcesses}</SelectItem>{APP_PROCESSES.map((value) => <SelectItem key={value} value={value}>{value}</SelectItem>)}</SelectContent>
      </Select> : null}
      <Input
        aria-label={t.environment} className="w-40" placeholder={t.anyEnvironment} value={environment}
        onChange={(event) => setEnvironment(event.target.value)} onBlur={commitEnvironment}
        onKeyDown={(event) => { if (event.key === 'Enter') commitEnvironment() }}
      />
    </div>
  )
}
