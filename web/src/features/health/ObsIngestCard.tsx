import { useQuery } from "@tanstack/react-query";

import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { privateRequest } from "@/features/settings/privateApi";
import type { components } from "@/lib/api.gen";
import { fmt } from "@/lib/format";
import { pagesReportHealth } from "@/messages/pagesReportHealth";

type ObsIngestHealth = components["schemas"]["ObsIngestHealth"];

/** Logs and metrics accepted and rejected per UTC day for one app project, last 7 days. */
export function ObsIngestCard({ siteId, name }: { siteId: number; name: string }) {
  const ingest = useQuery({
    queryKey: ["obs-ingest", siteId],
    queryFn: () => privateRequest<ObsIngestHealth>("GET", `/api/private/sites/${siteId}/obs/ingest`),
    refetchInterval: 60_000,
  });
  const days = ingest.data?.days ?? [];
  const active = days.some((d) => d.logs_accepted + d.logs_rejected + d.metrics_accepted + d.metrics_rejected > 0);
  return (
    <Card>
      <CardHeader>
        <CardTitle>{pagesReportHealth.obsCard.title(name)}</CardTitle>
        <CardDescription>{pagesReportHealth.obsCard.description}</CardDescription>
      </CardHeader>
      <CardContent>
        {ingest.isError ? <p role="alert" className="text-sm text-destructive">{ingest.error.message}</p> : null}
        {ingest.isSuccess && !active ? <p className="text-sm text-muted-foreground">{pagesReportHealth.obsCard.empty}</p> : null}
        {active ? (
          <table className="w-full text-sm" aria-label={pagesReportHealth.obsCard.tableLabel(name)}>
            <thead>
              <tr className="text-start text-xs text-muted-foreground">
                <th scope="col" className="font-normal">{pagesReportHealth.obsCard.day}</th>
                <th scope="col" className="text-end font-normal">{pagesReportHealth.obsCard.logsAccepted}</th>
                <th scope="col" className="text-end font-normal">{pagesReportHealth.obsCard.logsRejected}</th>
                <th scope="col" className="text-end font-normal">{pagesReportHealth.obsCard.metricsAccepted}</th>
                <th scope="col" className="text-end font-normal">{pagesReportHealth.obsCard.metricsRejected}</th>
              </tr>
            </thead>
            <tbody>
              {[...days].reverse().map((d) => (
                <tr key={d.day}>
                  <th scope="row" className="text-start font-normal">{d.day}</th>
                  <td className="text-end tabular-nums">{fmt.number(d.logs_accepted)}</td>
                  <td className="text-end tabular-nums">{fmt.number(d.logs_rejected)}</td>
                  <td className="text-end tabular-nums">{fmt.number(d.metrics_accepted)}</td>
                  <td className="text-end tabular-nums">{fmt.number(d.metrics_rejected)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        ) : null}
      </CardContent>
    </Card>
  );
}
