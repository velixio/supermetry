import type { ReactNode } from 'react'
import { useCapability } from '@/lib/authorization'
import { FeatureEmptyState } from '@/features/onboarding/FeatureEmptyState'
import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { ErrorState } from '@/components/ErrorState'
import { Field, FieldLabel } from '@/components/ui/field'
import { Skeleton } from '@/components/ui/skeleton'
import type { Filter } from '@/lib/search'

import { useRetentionReport } from './api'
import { RetentionHeatmap } from './RetentionHeatmap'
import type { RetentionIdentity, RetentionInterval } from './types'
import { pagesReportRetention } from '@/messages/pagesReportRetention'

type RetentionPageProps = {
  siteId: number
  dateRange: { from: string; to: string }
  filters: Filter[]
  interval: RetentionInterval
  identity: RetentionIdentity
  profilesEnabled: boolean
  app?: boolean
  onIntervalChange: (interval: RetentionInterval) => void
  onIdentityChange: (identity: RetentionIdentity) => void
  /** Filter and date controls, placed in the page header row. */
  toolbar?: ReactNode
}

function RetentionContent({ siteId, dateRange, filters, interval, identity, profilesEnabled, onIntervalChange, onIdentityChange, app = false, toolbar }: RetentionPageProps) {
  const report = useRetentionReport(siteId, dateRange, filters, interval, identity)

  return (
    <PageContainer>
      <PageHeader
        title={pagesReportRetention.page.title}
        description={
          identity === 'profile'
            ? pagesReportRetention.page.descriptionProfile
            : app ? pagesReportRetention.page.descriptionApp : pagesReportRetention.page.descriptionAnonymous
        }
        actions={
          <>
            {toolbar}
            {profilesEnabled ? (
              <Field className="w-auto">
                <FieldLabel htmlFor="retention-identity" className="sr-only">{pagesReportRetention.page.identifyBy}</FieldLabel>
                <select
                  className="h-8 rounded-md border bg-background px-2 text-sm outline-none focus-visible:ring-2 focus-visible:ring-ring"
                  id="retention-identity"
                  title={pagesReportRetention.page.identifyBy}
                  value={identity}
                  onChange={(event) => onIdentityChange(event.target.value as RetentionIdentity)}
                >
                  <option value="anonymous">{pagesReportRetention.page.identities.anonymous}</option>
                  <option value="profile">{pagesReportRetention.page.identities.profile}</option>
                </select>
              </Field>
            ) : null}
            <Field className="w-auto">
              <FieldLabel htmlFor="retention-interval" className="sr-only">{pagesReportRetention.page.groupBy}</FieldLabel>
              <select
                className="h-8 rounded-md border bg-background px-2 text-sm outline-none focus-visible:ring-2 focus-visible:ring-ring"
                id="retention-interval"
                title={pagesReportRetention.page.groupBy}
                value={interval}
                onChange={(event) => onIntervalChange(event.target.value as RetentionInterval)}
              >
                <option value="day">{pagesReportRetention.page.intervals.day}</option>
                <option value="week">{pagesReportRetention.page.intervals.week}</option>
                <option value="month">{pagesReportRetention.page.intervals.month}</option>
              </select>
            </Field>
          </>
        }
      />
      {report.isError ? (
        <ErrorState level="page" detail={report.error?.detail} onRetry={() => void report.refetch()} />
      ) : report.isPending || report.isLoading ? (
        <div aria-label={pagesReportRetention.page.loading} className="flex flex-col gap-3 rounded-lg bg-card p-4">
          <Skeleton className="h-10 w-full" />
          <Skeleton className="h-10 w-4/5" />
          <Skeleton className="h-10 w-3/5" />
        </div>
      ) : !report.data || report.data.cohorts.length === 0 ? (
        <FeatureEmptyState kind="retention" />
      ) : (
        <RetentionHeatmap
          cohorts={report.data.cohorts}
          identityWindow={report.data.identity_window}
          interval={interval}
          retentionMode={report.data.retention_mode}
        />
      )}
    </PageContainer>
  )
}

export function RetentionPage(props: RetentionPageProps) {
  const canReadProfiles = useCapability('profiles.read')
  return <RetentionContent {...props} profilesEnabled={props.profilesEnabled && canReadProfiles} identity={canReadProfiles ? props.identity : 'anonymous'} />
}
