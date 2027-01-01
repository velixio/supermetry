import { useState } from "react";
import { ChevronDown, ChevronRight } from "lucide-react";

import type { components } from "@/lib/api.gen";
import { fmt } from "@/lib/format";
import { Badge } from "@/components/ui/badge";
import { en } from "@/messages/en";
import { pagesReportHealth } from "@/messages/pagesReportHealth";
import { DroppedTrafficCard, reasonLabels } from "./DroppedTrafficCard";

type Site = components["schemas"]["SiteDropHealth"];

// These counters describe data stored with corrections or missing details.
const stored = new Set(["clock_skew", "dimension_overflow", "app_details_skipped", "app_minidump_event_lost"]);

function label(reason: string) {
  return reasonLabels()[reason] ?? reason;
}

function summarize(site: Site, name?: string) {
  const visible = site.reasons.filter((r) => r.today || r.previous_7_days);
  const drops = visible.filter((r) => !stored.has(r.reason));
  const today = drops.reduce((sum, r) => sum + r.today, 0);
  const previous = drops.reduce((sum, r) => sum + r.previous_7_days, 0);
  const main = drops.filter((r) => r.today).sort((a, b) => b.today - a.today)[0];
  return {
    site, visible, drops, today, previous, main,
    name: name || site.site_public_id || pagesReportHealth.droppedCard.projectFallback(site.site_id),
    otherSpikes: visible.filter((r) => r.spike && r !== main),
    active: visible.length > 0 || site.top_bot_rules.length > 0,
  };
}

function Reason({ reason }: { reason: Site["reasons"][number] }) {
  return (
    <div>
      {label(reason.reason)}
      {reason.spike && <Badge variant="destructive" className="max-w-full whitespace-normal sm:ms-1">{pagesReportHealth.droppedCard.spike}</Badge>}
    </div>
  );
}

function ProjectRow({ row }: { row: ReturnType<typeof summarize> }) {
  const [open, setOpen] = useState(false);
  const Chevron = open ? ChevronDown : ChevronRight;
  return (
    <tbody className="border-t">
      <tr>
        <th scope="row" className="text-start font-medium">
          <button
            type="button"
            aria-expanded={open}
            onClick={() => setOpen(!open)}
            className="flex min-h-9 w-full cursor-pointer items-center gap-1 py-2 text-start hover:underline"
          >
            <Chevron className="size-4 shrink-0 rtl:-scale-x-100" aria-hidden />
            <bdi>{row.name}</bdi>
          </button>
        </th>
        <td className="ps-1 text-end font-medium tabular-nums">{fmt.full(row.today)}</td>
        <td className="ps-2 text-end tabular-nums">{fmt.full(row.previous / 7)}</td>
        <td className="py-2 ps-2 sm:ps-3">
          {row.main ? <Reason reason={row.main} /> : "—"}
          {row.otherSpikes.map((reason) => <Reason key={reason.reason} reason={reason} />)}
        </td>
      </tr>
      {open && (
        <tr>
          <td colSpan={4}><DroppedTrafficCard site={row.site} name={row.name} /></td>
        </tr>
      )}
    </tbody>
  );
}

function Explanation({ reason }: { reason: string }) {
  return (
    <p className="text-sm text-muted-foreground">
      <span className="font-medium text-foreground">{label(reason)}:</span>{" "}
      {pagesReportHealth.explanations[reason] ?? pagesReportHealth.explanationFallback}
    </p>
  );
}

export function DroppedTraffic({ sites, siteNames }: { sites: Site[]; siteNames?: Record<number, string> }) {
  const t = pagesReportHealth.page;
  const rows = sites.map((site) => summarize(site, siteNames?.[site.site_id]));
  const active = rows.filter((row) => row.active).sort((a, b) => b.today - a.today || b.previous - a.previous);
  const clear = rows.filter((row) => !row.active);
  const reasons = new Set<string>();
  const totals = new Map<string, number>();
  let total = 0;
  for (const row of active) {
    total += row.today;
    for (const r of row.visible) reasons.add(r.reason);
    for (const r of row.drops) {
      if (r.today) totals.set(r.reason, (totals.get(r.reason) ?? 0) + r.today);
    }
  }
  const main = [...totals].sort((a, b) => b[1] - a[1])[0];
  return (
    <section aria-labelledby="dropped-traffic-heading" className="flex flex-col gap-3 [overflow-wrap:anywhere]">
      <div>
        <h2 id="dropped-traffic-heading" className="sr-only">{t.dropped}</h2>
        {sites.length > 0 && (
          <p role="status" className="text-lg font-semibold">
            {main ? t.totalToday(total, label(main[0])) : t.noneToday}
          </p>
        )}
        <p className="text-sm text-muted-foreground">{t.droppedDescription}</p>
      </div>
      {active.length > 0 && (
        <div className="rounded-lg bg-card px-2 sm:px-4">
          <table aria-label={t.dropped} className="w-full table-fixed text-xs sm:text-sm">
            <thead className="text-xs text-muted-foreground">
              <tr>
                <th scope="col" className="w-[28%] py-2 text-start">{en.navigation.site}</th>
                <th scope="col" className="w-[17%] text-end">{en.dashboard.periods.today}</th>
                <th scope="col" className="w-[24%] py-2 ps-2 text-end">{t.average}</th>
                <th scope="col" className="ps-2 text-start sm:ps-3">{t.mainReason}</th>
              </tr>
            </thead>
            {active.map((row) => <ProjectRow key={row.site.site_id} row={row} />)}
          </table>
        </div>
      )}
      {clear.length > 0 && (
        <details className="rounded-lg bg-card px-3 text-sm">
          <summary className="cursor-pointer py-2">{t.clearProjects(fmt.full(clear.length))}</summary>
          <ul className="space-y-1 pb-3 text-muted-foreground">
            {clear.map((row) => <li key={row.site.site_id}><bdi>{row.name}</bdi></li>)}
          </ul>
        </details>
      )}
      {[...reasons].map((reason) => <Explanation key={reason} reason={reason} />)}
      <details id="drop-reason-explanations">
        <summary className="cursor-pointer py-1 text-sm font-medium">{t.whyDropped}</summary>
        <p className="mt-2 text-sm text-muted-foreground">{t.dropCounting}</p>
        <div className="mt-2 grid gap-3 sm:grid-cols-2">
          {Object.keys(reasonLabels()).map((reason) => <Explanation key={reason} reason={reason} />)}
        </div>
      </details>
    </section>
  );
}
