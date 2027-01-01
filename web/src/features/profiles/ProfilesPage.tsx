import type { ComponentProps } from 'react'
import { FeatureEmptyState } from '@/features/onboarding/FeatureEmptyState'
import { useCapability, AccessDenied } from '@/lib/authorization'
import { Link } from '@tanstack/react-router'
import { SearchIcon, UserRoundIcon } from 'lucide-react'

import { useMinWidth } from '@/hooks/use-min-width'
import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { ErrorState } from '@/components/ErrorState'
import { TimesIn } from '@/components/TimesIn'
import { ListPager } from '@/components/ListPager'
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from '@/components/ui/empty'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'

import { useProfiles } from './api'
import { fmt } from '@/lib/format'
import { dataErrors } from '@/messages/dataErrors'
import { pagesSiteProfiles } from '@/messages/pagesSiteProfiles'

type Paged<T> = T & Partial<{ total: number; total_capped: boolean }>

function formatDate(value: string, timeZone: string): string {
  if (!value) return '—'
  return fmt.date(value, timeZone)
}

function ProfilesPageContent({
  siteId,
  timeZone,
  orgId,
  orgSlug,
  siteSlug,
  search,
  cursor,
  page,
  onSearchChange,
  onFirst,
  onPrevious,
  onNext,
}: {
  siteId: number
  /** Zone of the project. */
  timeZone: string
  orgId: number
  orgSlug: string
  siteSlug: string
  search: string
  cursor?: string
  page: number
  onSearchChange: (search: string) => void
  onFirst: () => void
  onPrevious: () => void
  onNext: (cursor: string) => void
}) {
  const t = pagesSiteProfiles.profiles
  const showTable = useMinWidth('40rem')
  const profiles = useProfiles(siteId, orgId, search, cursor)
  const data = profiles.data as Paged<NonNullable<typeof profiles.data>> | undefined

  return (
    <PageContainer>
      <PageHeader title={t.title} description={t.description} />
      {profiles.isError ? (
        <ErrorState level="page" detail={profiles.error?.message} error={profiles.error} onRetry={() => void profiles.refetch?.()} />
      ) : profiles.isPending ? (
        <div aria-label={t.loading} className="flex flex-col gap-3">
          <Skeleton className="h-9 w-full" />
          <Skeleton className="h-52 w-full" />
        </div>
      ) : !profiles.data?.profiles_enabled && !search && !cursor && profiles.data?.data.length === 0 ? (
        <Empty>
          <UserRoundIcon aria-hidden="true" />
          <EmptyHeader>
            <EmptyTitle>{t.disabledTitle}</EmptyTitle>
            <EmptyDescription>{t.disabledDescription}</EmptyDescription>
          </EmptyHeader>
          <code className="max-w-full overflow-x-auto rounded-md bg-muted px-3 py-2 text-sm">supermetry.identify(&quot;user-123&quot;, {'{ plan: "pro" }'});</code>
          <p className="text-sm text-muted-foreground">{t.callOnEveryPage}</p>
        </Empty>
      ) : (
        <section className="flex flex-col gap-4">
          <div className="relative max-w-md">
            <SearchIcon aria-hidden="true" className="pointer-events-none absolute inset-s-3 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" />
            <Input
              aria-label={t.searchLabel}
              className="ps-9"
              placeholder={t.searchPlaceholder}
              role="searchbox"
              value={search}
              onChange={(event) => onSearchChange(event.target.value)}
            />
          </div>
          {profiles.data.data.length === 0 && !search && !cursor ? (
            <FeatureEmptyState kind="profiles" />
          ) : profiles.data.data.length === 0 ? (
            <Empty>
              <EmptyHeader>
                <EmptyTitle>{t.noneTitle}</EmptyTitle>
                <EmptyDescription>{search ? t.noneForSearch : t.noneYet}</EmptyDescription>
              </EmptyHeader>
            </Empty>
          ) : (
            <>
            {profiles.data.data_available_from ? <p className="rounded-md bg-muted px-3 py-2 text-sm text-muted-foreground" role="status">{dataErrors.common.rawRange(fmt.date(profiles.data.data_available_from, 'UTC'))}</p> : null}
            <TimesIn timeZone={timeZone} />
            {!showTable ? (
              <ul aria-label={t.tableLabel} className="flex flex-col gap-3 sm:hidden">
                {profiles.data.data.map((profile) => (
                  <li key={profile.id} className="rounded-lg bg-card px-4 py-3 text-sm wrap-anywhere">
                    <Link className="inline-flex min-h-11 max-w-full items-center font-medium hover:underline" params={{ org: orgSlug, site: siteSlug, id: String(profile.id) }} to="/app/$org/$site/profiles/$id">
                      {profile.external_id}
                    </Link>
                    <dl className="grid grid-cols-2 gap-x-3 gap-y-1 tabular-nums">
                      <dt className="text-muted-foreground">{t.columns.lastSeen}</dt>
                      <dd className="text-end">{formatDate(profile.last_seen_at, timeZone)}</dd>
                      <dt className="text-muted-foreground">{t.columns.sessions}</dt>
                      <dd className="text-end">{profile.sessions}</dd>
                      <dt className="text-muted-foreground">{t.columns.events}</dt>
                      <dd className="text-end">{profile.events}</dd>
                    </dl>
                  </li>
                ))}
              </ul>
            ) : (
              <div className="hidden rounded-lg bg-card sm:block">
                <Table aria-label={t.tableLabel}>
                  <TableHeader>
                    <TableRow>
                      <TableHead>{t.columns.externalId}</TableHead>
                      <TableHead>{t.columns.lastSeen}</TableHead>
                      <TableHead className="text-end">{t.columns.sessions}</TableHead>
                      <TableHead className="text-end">{t.columns.events}</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {profiles.data.data.map((profile) => (
                      <TableRow key={profile.id}>
                        <TableCell className="font-medium wrap-anywhere whitespace-normal">
                          <Link className="hover:underline" params={{ org: orgSlug, site: siteSlug, id: String(profile.id) }} to="/app/$org/$site/profiles/$id">
                            {profile.external_id}
                          </Link>
                        </TableCell>
                        <TableCell>{formatDate(profile.last_seen_at, timeZone)}</TableCell>
                        <TableCell className="text-end tabular-nums">{profile.sessions}</TableCell>
                        <TableCell className="text-end tabular-nums">{profile.events}</TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              </div>
            )}
            </>
          )}
          <ListPager
            fetching={profiles.isFetching}
            hasNext={Boolean(data?.next_cursor)}
            page={page}
            pageSize={25}
            rowCount={data?.data.length ?? 0}
            total={data?.total}
            totalCapped={data?.total_capped}
            onFirst={onFirst}
            onNext={() => data?.next_cursor && onNext(data.next_cursor)}
            onPrevious={onPrevious}
          />
        </section>
      )}
    </PageContainer>
  )
}

export function ProfilesPage(props: ComponentProps<typeof ProfilesPageContent>) {
  const allowed = useCapability('profiles.read')
  if (!allowed) return <AccessDenied subject={pagesSiteProfiles.profiles.deniedSubject} />
  return <ProfilesPageContent {...props} />
}
