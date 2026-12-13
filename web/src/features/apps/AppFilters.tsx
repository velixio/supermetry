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
  // Release options come from the unfiltered releases list for the same period.
  const t = appsCore.filters
  const releases = useAppReleases(siteId, { period: search.period }, timezone)
  const [environment, setEnvironment] = useState(search.environment ?? '')
  const set = (patch: Partial<AppSearch>) => onSearch({ ...search, ...patch })
  const commitEnvironment = () => { if ((search.environment ?? '') !== environment.trim()) set({ environment: environment.trim() || undefined }) }
  const releaseOptions = releases.data?.releases.map((item) => item.release) ?? []
  if (search.release && !releaseOptions.includes(search.release)) releaseOptions.unshift(search.release)
  return (
    <div className="flex flex-wrap gap-2">
      <Select value={search.period} onValueChange={(value) => set({ period: value as Period })}>
        <SelectTrigger aria-label={t.period}><SelectValue /></SelectTrigger>
        <SelectContent>{appPeriods().map(([value, label]) => <SelectItem key={value} value={value}>{label}</SelectItem>)}</SelectContent>
      </Select>
      <Select value={search.release ?? ALL} onValueChange={(value) => set({ release: value === ALL ? undefined : value })}>
        <SelectTrigger aria-label={t.release}><SelectValue /></SelectTrigger>
        <SelectContent><SelectItem value={ALL}>{t.allReleases}</SelectItem>{releaseOptions.map((value) => <SelectItem key={value} value={value}>{value}</SelectItem>)}</SelectContent>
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
