import { InfoTip } from '@/components/InfoTip'
import { OtherZone } from '@/components/TimesIn'
import { AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle, AlertDialogTrigger } from '@/components/ui/alert-dialog'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { fmt } from '@/lib/format'
import { appsCore } from '@/messages/appsCore'

import { useAppDebugFiles, useDeleteDebugFile } from './api'

const shortId = (id: string) => `${id.slice(0, 8)}…`

function size(bytes: number): string {
  if (bytes >= 1 << 20) return `${(bytes / (1 << 20)).toFixed(1)} MB`
  if (bytes >= 1 << 10) return `${Math.round(bytes / (1 << 10))} KB`
  return `${bytes} B`
}

/** The Symbols settings: uploaded debug files and the images events still miss. role gates deleting. */
export function DebugFiles({ siteId, timezone, role }: { siteId: number; timezone: string; role?: string }) {
  const t = appsCore.debugFiles
  const files = useAppDebugFiles(siteId)
  const remove = useDeleteDebugFile(siteId)
  const canEdit = role === 'owner' || role === 'admin' || role === 'editor'
  const canEditOrgWide = role === 'owner' || role === 'admin'
  if (files.isPending) return <p role="status" className="text-sm text-muted-foreground">{t.loading}</p>
  if (files.isError) return <p role="alert" className="text-sm text-destructive">{files.error.message}</p>
  const { files: uploaded, missing } = files.data
  return (
    <div className="flex min-w-0 flex-col gap-6">
      <Card>
        <CardHeader>
          <CardTitle>{t.missingTitle} <InfoTip label={t.aboutMissing}>{t.missingTip}</InfoTip></CardTitle>
        </CardHeader>
        <CardContent>
          {missing.length > 0 ? <OtherZone timeZone={timezone} /> : null}
          {missing.length === 0 ? <p className="text-sm text-muted-foreground">{t.nothingMissing}</p> : (
            <Table aria-label={t.missingTitle}>
              <TableHeader><TableRow><TableHead>{t.kind}</TableHead><TableHead>{t.file}</TableHead><TableHead>{t.debugId}</TableHead><TableHead>{t.arch}</TableHead><TableHead className="text-end">{t.events}</TableHead><TableHead>{t.lastSeen}</TableHead></TableRow></TableHeader>
              <TableBody>
                {missing.map((m) => (
                  <TableRow key={`${m.kind}-${m.debug_id}`}>
                    <TableCell>{m.kind === 'proguard' ? t.proguardMapping : m.kind}</TableCell>
                    <TableCell>{m.code_file || '—'}</TableCell>
                    <TableCell><code className="font-mono text-xs">{m.debug_id}</code></TableCell>
                    <TableCell>{m.arch || '—'}</TableCell>
                    <TableCell className="text-end tabular-nums">{fmt.number(m.events)}</TableCell>
                    <TableCell>{fmt.date(m.last_seen, timezone)}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </CardContent>
      </Card>
      <Card>
        <CardHeader>
          <CardTitle>{t.title}</CardTitle>
          <CardDescription>{t.uploadedWith.beforeCommands} <code>sentry-cli debug-files upload</code>{t.uploadedWith.betweenCommands} <code>sentry-cli upload-proguard</code> {t.uploadedWith.afterCommands}</CardDescription>
          <CardDescription>{t.storage}</CardDescription>
        </CardHeader>
        <CardContent>
          {remove.isError ? <p role="alert" className="mb-2 text-sm text-destructive">{remove.error.message}</p> : null}
          {uploaded.length === 0 ? <p className="text-sm text-muted-foreground">{t.noneUploaded}</p> : (
            <Table aria-label={t.title}>
              <TableHeader><TableRow><TableHead>{t.kind}</TableHead><TableHead>{t.name}</TableHead><TableHead>{t.debugId}</TableHead><TableHead>{t.arch}</TableHead><TableHead>{t.state}</TableHead><TableHead className="text-end">{t.size}</TableHead><TableHead><span className="sr-only">{t.actions}</span></TableHead></TableRow></TableHeader>
              <TableBody>
                {uploaded.map((f) => (
                  <TableRow key={f.id}>
                    <TableCell>{f.kind}{f.org_wide ? <Badge className="ms-2" variant="outline">{t.orgWide}</Badge> : null}</TableCell>
                    <TableCell className="max-w-64 min-w-40 whitespace-normal wrap-anywhere">{f.object_name || '—'}</TableCell>
                    <TableCell><code className="font-mono text-xs">{f.debug_id}</code></TableCell>
                    <TableCell>{f.arch || '—'}</TableCell>
                    <TableCell><Badge variant={f.cache_state === 'error' ? 'destructive' : 'secondary'}>{f.cache_state}</Badge></TableCell>
                    <TableCell className="text-end tabular-nums">{size(f.size)}</TableCell>
                    <TableCell className="text-end">
                      {canEdit && (!f.org_wide || canEditOrgWide) ? (
                        <AlertDialog>
                          <AlertDialogTrigger asChild><Button type="button" variant="outline" size="sm" aria-label={t.deleteNamed(f.object_name || shortId(f.debug_id))}>{t.delete}</Button></AlertDialogTrigger>
                          <AlertDialogContent>
                            <AlertDialogHeader>
                              <AlertDialogTitle>{t.deleteTitle}</AlertDialogTitle>
                              <AlertDialogDescription>
                                {f.org_wide ? t.deleteDescriptionOrgWide : t.deleteDescription}
                              </AlertDialogDescription>
                            </AlertDialogHeader>
                            <AlertDialogFooter>
                              <AlertDialogCancel>{t.cancel}</AlertDialogCancel>
                              <AlertDialogAction onClick={() => remove.mutate(f.id)}>{t.deleteFile}</AlertDialogAction>
                            </AlertDialogFooter>
                          </AlertDialogContent>
                        </AlertDialog>
                      ) : null}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </CardContent>
      </Card>
    </div>
  )
}
