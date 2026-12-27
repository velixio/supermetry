import type { ReactNode } from 'react'

import { fmt } from '@/lib/format'
import { mainAdmin } from '@/messages/mainAdmin'
import { pagesAdmin } from '@/messages/pagesAdmin'
import { useAdminSystem } from './adminApi'
import { AdminPage, ErrorLine, formatDate, versionCheckNotice } from './AdminCommon'
import { StoredNames } from './StoredNames'

const formatBytes = (value: number | null | undefined) => (value === null || value === undefined ? pagesAdmin.system.notAvailable : fmt.bytes(value))

export function formatUptime(seconds: number) {
  const d = Math.floor(seconds / 86400)
  const h = Math.floor((seconds % 86400) / 3600)
  const m = Math.floor((seconds % 3600) / 60)
  return d > 0 ? `${d}d ${h}h` : h > 0 ? `${h}h ${m}m` : `${m}m`
}

function Card({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="flex flex-col gap-1 rounded-lg bg-card p-4 text-sm" aria-label={title}>
      <h2 className="text-sm font-semibold">{title}</h2>
      {children}
    </section>
  )
}

export function AdminSystemPage() {
  const system = useAdminSystem()
  const s = system.data
  const pct = s ? Math.min(100, Math.round((s.database.connections / Math.max(1, s.database.max_connections)) * 100)) : 0
  return (
    <AdminPage title={mainAdmin.system}>
      <ErrorLine error={system.error} />
      {system.isPending ? <p role="status" className="text-sm text-muted-foreground">{mainAdmin.loading}</p> : null}
      {s ? (
        <div className="grid gap-3 md:grid-cols-2">
          <Card title={pagesAdmin.system.version}>
            <p>{s.version}</p>
            <p className="text-muted-foreground">{pagesAdmin.system.schema(s.schema_version, s.latest_schema_version)}</p>
            <p className="text-muted-foreground">{pagesAdmin.system.uptime(formatUptime(s.uptime_seconds))}</p>
          </Card>
          <Card title={pagesAdmin.system.database}>
            <p>{formatBytes(s.database.size_bytes)}</p>
            <div role="progressbar" aria-label={pagesAdmin.system.connectionsLabel} aria-valuemin={0} aria-valuemax={s.database.max_connections} aria-valuenow={s.database.connections} className="h-2 w-full overflow-hidden rounded bg-muted">
              <div className="h-full bg-primary" style={{ width: `${pct}%` }} />
            </div>
            <p className="text-muted-foreground">{pagesAdmin.system.connections(s.database.connections, s.database.max_connections)}</p>
          </Card>
          {/* An older server, for example during an update, does not send the names. */}
          {(s.stored_names as typeof s.stored_names | undefined) ? (
            <Card title={pagesAdmin.system.names.title}>
              <StoredNames names={s.stored_names} />
            </Card>
          ) : null}
          <Card title={pagesAdmin.system.diskFree}>
            <p>{pagesAdmin.system.dataFree(formatBytes(s.data_dir?.free_bytes))} <span className="text-muted-foreground">{s.data_dir?.path}</span></p>
            <p>{pagesAdmin.system.replaysFree(formatBytes(s.replay_dir?.free_bytes))} <span className="text-muted-foreground">{s.replay_dir?.path}</span></p>
          </Card>
          <Card title={pagesAdmin.system.ingest}>
            <p>{pagesAdmin.system.queueDepth(s.ingest.queue_depth.toLocaleString())}</p>
            <p>{pagesAdmin.system.dropped(s.ingest.drops_503.toLocaleString())}</p>
            <p className="text-muted-foreground">{pagesAdmin.system.accepted(s.ingest.accepted_total.toLocaleString())}</p>
          </Card>
          <Card title={pagesAdmin.system.jobs}>
            <ul>{s.jobs.map((job) => <li key={job.name} className="flex justify-between gap-2"><span>{job.name}</span><span className="text-muted-foreground">{formatDate(job.last_run_at, pagesAdmin.system.neverRun)}</span></li>)}</ul>
          </Card>
          <Card title={pagesAdmin.system.emailAndUpdates}>
            <p>{s.smtp_configured ? pagesAdmin.system.smtpConfigured : pagesAdmin.system.smtpNotConfigured}</p>
            <p role="status">
              {versionCheckNotice(s.update) ?? (s.update.update_available ? pagesAdmin.system.updateAvailable(s.update.latest_version ?? '') : pagesAdmin.system.upToDate)}
            </p>
            {s.update.check_error ? <p className="text-destructive">{s.update.check_error}</p> : null}
            <p className="text-muted-foreground">{s.update.checked_at ? pagesAdmin.system.checked(formatDate(s.update.checked_at)) : pagesAdmin.system.checkedNever}</p>
          </Card>
        </div>
      ) : null}
    </AdminPage>
  )
}
