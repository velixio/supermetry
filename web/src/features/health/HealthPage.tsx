import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { useQuery } from "@tanstack/react-query";

import { fmt } from "@/lib/format";
import type { components } from "@/lib/api.gen";
import { privateRequest } from "@/features/settings/privateApi";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { DroppedTrafficCard, reasonLabels } from "./DroppedTrafficCard";
import { ObsIngestCard } from "./ObsIngestCard";
import { LeftStoragesNotice } from "./LeftStoragesNotice";
import { OpenErasuresCard, type ErasureSite } from "./OpenErasuresCard";
import { pagesReportHealth } from "@/messages/pagesReportHealth";

type Health = components["schemas"]["DataHealthResponse"];
type HealthCounterKey = Exclude<
  keyof Health,
  | "failed_profile_erasures"
  | "failed_app_user_erasures"
  | "rollup_backfill"
  | "site_drops"
  | "instance_scope"
  | "writer_problem"
>;

// Labels live in the catalogue under page.counters, looked up by key when rendering.
const counters: { key: HealthCounterKey; suffix?: string }[] = [
  { key: "ingest_rate" },
  { key: "drops_503" },
  { key: "bots_filtered" },
  { key: "queue_depth" },
  { key: "close_lag_seconds", suffix: "s" },
];

const collectionCounters: { key: HealthCounterKey }[] = [
  { key: "duplicates" },
  { key: "late_drops" },
  { key: "clock_skew_clamps" },
];

export function HealthPage({ orgId, version = "dev", appSites = [], siteNames, erasureSites = [], storagesOrg }: { /** Address of the organization, for its owners only. */ storagesOrg?: string; siteNames?: Record<number, string>; orgId?: number; version?: string; appSites?: { id: number; name: string }[]; erasureSites?: ErasureSite[] } = {}) {
  const health = useQuery({
    queryKey: ["data-health", orgId],
    queryFn: () =>
      privateRequest<Health>("GET", "/api/private/health", { orgId }),
    refetchInterval: 5_000,
  });
  const instanceScope = health.data ? health.data.instance_scope : true;
  const writerProblem = health.data?.writer_problem;
  return (
    <PageContainer>
      <PageHeader
        title={pagesReportHealth.page.title}
        description={
          <>
            {pagesReportHealth.page.description}
            <span className="mt-1 block text-xs">Supermetry {version || "dev"}</span>
          </>
        }
      />
      {instanceScope && health.data?.rollup_backfill.status === "running" ? (
        <p
          role="status"
          className="rounded-md bg-muted/50 px-3 py-2 text-sm"
        >
          {pagesReportHealth.page.backfill(health.data.rollup_backfill.days_done, health.data.rollup_backfill.total_days)}
        </p>
      ) : null}
      {instanceScope && writerProblem && writerProblem !== "none" ? (
        <Alert variant="destructive">
          <AlertTitle>
            {writerProblem === "partition"
              ? pagesReportHealth.page.writerTitleSomeDays
              : pagesReportHealth.page.writerTitle}
          </AlertTitle>
          <AlertDescription>
            {pagesReportHealth.page.writerProblems[writerProblem]}
          </AlertDescription>
        </Alert>
      ) : null}
      {instanceScope &&
      health.data &&
      health.data.failed_profile_erasures > 0 ? (
        <Alert variant="destructive">
          <AlertTitle>{pagesReportHealth.page.erasureTitle}</AlertTitle>
          <AlertDescription>
            {pagesReportHealth.page.erasureBody(health.data.failed_profile_erasures)}
          </AlertDescription>
        </Alert>
      ) : null}
      {instanceScope &&
      health.data &&
      health.data.failed_app_user_erasures > 0 ? (
        <Alert variant="destructive">
          <AlertTitle>{pagesReportHealth.page.appErasureTitle}</AlertTitle>
          <AlertDescription>
            {pagesReportHealth.page.appErasureBody(health.data.failed_app_user_erasures)}
          </AlertDescription>
        </Alert>
      ) : null}
      {storagesOrg ? <LeftStoragesNotice org={storagesOrg} /> : null}
      {erasureSites.map((site) => (
        <OpenErasuresCard key={site.id} orgId={orgId} site={site} />
      ))}
      {instanceScope ? (
        <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
          {counters.map((counter) => (
            <section
              className="rounded-lg bg-card p-5"
              key={counter.key}
            >
              <h2 className="text-sm font-medium text-muted-foreground">
                {pagesReportHealth.page.counters[counter.key as keyof typeof pagesReportHealth.page.counters]}
              </h2>
              <p className="mt-2 text-3xl font-semibold tabular-nums">
                {health.data
                  ? `${fmt.number(health.data[counter.key])}${counter.suffix ?? ""}`
                  : "—"}
              </p>
            </section>
          ))}
        </div>
      ) : null}
      {instanceScope ? (
        <section
          aria-labelledby="collection-heading"
          className="flex flex-col gap-3"
        >
          <div>
            <h2 id="collection-heading" className="text-lg font-semibold">
              {pagesReportHealth.page.collection}
            </h2>
            <p className="text-sm text-muted-foreground">
              {pagesReportHealth.page.collectionDescription}
            </p>
          </div>
          <div className="grid gap-4 sm:grid-cols-3">
            {collectionCounters.map((counter) => (
              <div className="rounded-lg bg-card p-5" key={counter.key}>
                <h3 className="text-sm font-medium text-muted-foreground">
                  {pagesReportHealth.page.counters[counter.key as keyof typeof pagesReportHealth.page.counters]}
                </h3>
                <p className="mt-2 text-3xl font-semibold tabular-nums">
                  {health.data ? fmt.number(health.data[counter.key]) : "—"}
                </p>
              </div>
            ))}
          </div>
        </section>
      ) : null}
      <section
        aria-labelledby="dropped-traffic-heading"
        className="flex flex-col gap-3"
      >
        <div>
          <h2 id="dropped-traffic-heading" className="text-lg font-semibold">
            {pagesReportHealth.page.dropped}
          </h2>
          <p className="text-sm text-muted-foreground">
            {pagesReportHealth.page.droppedDescription}
          </p>
          <a
            className="text-sm text-primary underline-offset-4 hover:underline"
            href="#drop-reason-explanations"
          >
            {pagesReportHealth.page.whyDropped}
          </a>
        </div>
        <div className="grid gap-4 lg:grid-cols-2">
          {(health.data?.site_drops ?? []).map((site) => (
            <DroppedTrafficCard key={site.site_id} site={site} name={siteNames?.[site.site_id]} />
          ))}
        </div>
        {appSites.length ? (
          <div className="grid gap-4 lg:grid-cols-2" aria-label={pagesReportHealth.page.obsIntake}>
            {appSites.map((site) => (
              <ObsIngestCard key={site.id} siteId={site.id} name={site.name} />
            ))}
          </div>
        ) : null}
        <div
          id="drop-reason-explanations"
          className="grid gap-2 text-xs text-muted-foreground sm:grid-cols-2"
        >
          {Object.entries(reasonLabels()).map(([reason, label]) => (
            <p key={reason}>
              <span className="font-medium text-foreground">{label}:</span>{" "}
              {reasonExplanation(reason)}
            </p>
          ))}
        </div>
      </section>
      {health.error ? (
        <p role="alert" className="text-sm text-destructive">
          {health.error.message}
        </p>
      ) : null}
    </PageContainer>
  );
}

function reasonExplanation(reason: string): string {
  return pagesReportHealth.explanations[reason] ?? pagesReportHealth.explanationFallback;
}
