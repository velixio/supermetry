import { Link } from '@tanstack/react-router'
import { useState } from 'react'

import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { useAppAssignees } from '@/features/apps/api'
import { type AlertRule, useAlerts, useDeleteAlert, useSaveAlert } from '@/features/settings/alertsApi'
import { useFormChannels } from '@/features/settings/MissingChannels'
import { uiAlerts as t } from '@/messages/uiAlerts'

import { useMonitors } from './MonitorsPage'
import { RuleBuilder } from './RuleBuilder'
import { describeRule } from './ruleTypes'

/** The rule list and builder of an app project. */
export function AppAlertsPage({ orgId, orgSlug, siteId, siteSlug }: { orgId: number; orgSlug: string; siteId: number; siteSlug: string }) {
  const alerts = useAlerts(siteId, orgId)
  const { channels, known: channelsKnown, refresh: refreshChannels } = useFormChannels(orgId)
  const assignees = useAppAssignees(siteId)
  const monitors = useMonitors(siteId)
  const save = useSaveAlert(siteId, orgId)
  const remove = useDeleteAlert(siteId, orgId)
  const [editing, setEditing] = useState<AlertRule | null | undefined>(undefined)
  const rules = (alerts.data?.data ?? []).filter((alert) => alert.kind === 'app_rule')
  const failure = alerts.error ?? channels.error ?? remove.error

  return (
    <PageContainer width="narrow">
      <PageHeader
        title={t.rules.title}
        description={t.rules.description}
        actions={(
          <div className="flex gap-2">
            <Button variant="outline" asChild><Link to="/app/$org/$site/settings/alert-silences" params={{ org: orgSlug, site: siteSlug }}>{t.rules.silences}</Link></Button>
            <Button onClick={() => setEditing(null)}>{t.rules.create}</Button>
          </div>
        )}
      />
      {failure ? <p role="alert" className="text-sm text-destructive">{failure.message}</p> : null}
      {alerts.data && rules.length === 0 ? (
        <p className="rounded-lg bg-card p-5 text-sm text-muted-foreground">{t.rules.empty}</p>
      ) : null}
      <div className="flex flex-col gap-3">
        {rules.map((alert) => (
          <section aria-label={t.rules.ruleAria(String(alert.name ?? alert.id))} className="flex flex-wrap items-center justify-between gap-3 rounded-lg bg-card p-4" key={alert.id}>
            <div className="min-w-0">
              <div className="flex items-center gap-2">
                <h2 className="font-medium">{alert.name}</h2>
                {alert.enabled ? null : <Badge variant="secondary">{t.common.disabled}</Badge>}
              </div>
              <p className="text-sm text-muted-foreground">{describeRule(alert.rule)}</p>
            </div>
            <div className="flex flex-wrap gap-2">
              <Button variant="outline" asChild><Link to="/app/$org/$site/settings/notification-history" params={{ org: orgSlug, site: siteSlug }} search={{ alertId: alert.id }}>{t.common.history}</Link></Button>
              <Button variant="outline" onClick={() => { refreshChannels(); setEditing(alert) }}>{t.common.edit}</Button>
              <Button variant="outline" disabled={remove.isPending} onClick={() => remove.mutate(alert.id)}>{t.common.delete}</Button>
            </div>
          </section>
        ))}
      </div>
      <RuleBuilder
        alert={editing}
        channels={channels.data?.data ?? []}
        channelsKnown={channelsKnown}
        assignees={assignees.data?.members ?? []}
        monitorSlugs={(monitors.data?.monitors ?? []).map((m) => m.slug)}
        orgSlug={orgSlug}
        error={save.error}
        pending={save.isPending}
        onClose={() => { save.reset(); setEditing(undefined) }}
        onSave={async (input) => {
          await save.mutateAsync({ id: editing?.id, input })
          setEditing(undefined)
        }}
      />
    </PageContainer>
  )
}
