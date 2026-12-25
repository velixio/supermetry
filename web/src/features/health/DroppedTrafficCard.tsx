import type { components } from "@/lib/api.gen";
import { fmt } from "@/lib/format";
import { Badge } from "@/components/ui/badge";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Separator } from "@/components/ui/separator";
import { pagesReportHealth } from "@/messages/pagesReportHealth";

type SiteDropHealth = components["schemas"]["SiteDropHealth"];

/** Labels of the drop reasons, read from the catalogue at call time so they follow the active language. */
export function reasonLabels(): Record<string, string> {
  return pagesReportHealth.reasons;
}

export function DroppedTrafficCard({ site, name }: { site: SiteDropHealth; name?: string }) {
  const visible = site.reasons.filter((reason) => reason.today > 0 || reason.previous_7_days > 0);
  return (
    <Card>
      <CardHeader>
        <CardTitle>{name || site.site_public_id || pagesReportHealth.droppedCard.projectFallback(site.site_id)}</CardTitle>
        <CardDescription>{pagesReportHealth.droppedCard.description}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {visible.length ? (
          <div className="flex flex-col gap-2">
            {visible.map((reason) => (
              <div className="grid grid-cols-[minmax(0,1fr)_auto_auto_auto] items-center gap-3 text-sm" key={reason.reason}>
                <span className="break-words">{reasonLabels()[reason.reason] ?? reason.reason}</span>
                <span className="font-medium tabular-nums">{fmt.number(reason.today)}</span>
                <span className="text-xs text-muted-foreground">{pagesReportHealth.droppedCard.previousSevenDays(fmt.number(reason.previous_7_days))}</span>
                {reason.spike ? <Badge variant="destructive">{pagesReportHealth.droppedCard.spike}</Badge> : <span />}
              </div>
            ))}
          </div>
        ) : <p className="text-sm text-muted-foreground">{pagesReportHealth.droppedCard.empty}</p>}
        {site.top_bot_rules.length ? (
          <div className="flex flex-col gap-2">
            <Separator />
            <p className="text-xs font-medium text-muted-foreground">{pagesReportHealth.droppedCard.topBotRules}</p>
            {site.top_bot_rules.map((rule) => (
              <div className="flex items-center justify-between gap-3 text-sm" key={rule.rule}>
                <code className="truncate text-xs">{rule.rule}</code>
                <span className="tabular-nums">{fmt.number(rule.count)}</span>
              </div>
            ))}
          </div>
        ) : null}
      </CardContent>
    </Card>
  );
}
