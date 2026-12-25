import { Badge } from '@/components/ui/badge'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { mainAdmin } from '@/messages/mainAdmin'
import { formatDate } from './AdminCommon'
import type { AdminUpdateJob } from './adminApi'

function resultVariant(status: AdminUpdateJob['status']) {
  if (status === 'complete') return 'secondary' as const
  if (status === 'failed' || status === 'recovery_required') return 'destructive' as const
  return 'outline' as const
}

// UpdateHistory lists the most recent update attempts, newest first, below the update card.
export function UpdateHistory({ jobs }: { jobs: AdminUpdateJob[] }) {
  return (
    <Card className="max-w-xl">
      <CardHeader>
        <CardTitle>{mainAdmin.updateHistory}</CardTitle>
        <CardDescription>{mainAdmin.updateHistoryDescription}</CardDescription>
      </CardHeader>
      <CardContent>
        {jobs.length === 0 ? (
          <p className="text-sm text-muted-foreground">{mainAdmin.updateHistoryEmpty}</p>
        ) : (
          <Table aria-label={mainAdmin.updateHistory} className="max-sm:[&_:is(td,th)]:px-1">
            <TableHeader>
              <TableRow>
                <TableHead>{mainAdmin.historyVersion}</TableHead>
                <TableHead>{mainAdmin.historyResult}</TableHead>
                <TableHead>{mainAdmin.historyWhen}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {jobs.map((job) => (
                <TableRow key={job.id}>
                  <TableCell className="font-mono text-xs max-sm:whitespace-normal">{job.from_version} → {job.target_version}</TableCell>
                  <TableCell><Badge className="max-sm:shrink max-sm:whitespace-normal" variant={resultVariant(job.status)}>{mainAdmin.updateStages[job.status]}</Badge></TableCell>
                  <TableCell className="text-muted-foreground max-sm:text-xs max-sm:whitespace-normal">{formatDate(job.finished_at ?? job.created_at)}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </CardContent>
    </Card>
  )
}
