import { useInfiniteQuery, useMutation, useQueryClient } from "@tanstack/react-query";
import { useRef, useState } from "react";

import { OtherZone } from "@/components/TimesIn";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { formatInZone } from "@/features/apps/alerts/maintenance";
import { privateRequest } from "@/features/settings/privateApi";
import type { components } from "@/lib/api.gen";
import { useLoadMore } from "@/lib/useLoadMore";
import { pagesReportHealth } from "@/messages/pagesReportHealth";

type OpenErasure = components["schemas"]["OpenProfileErasure"];
type OpenErasures = components["schemas"]["OpenProfileErasureList"];

export type ErasureSite = { id: number; name: string; timezone: string };

/** Profile deletions of one project that are not finished, by number. Nothing if there are none. */
export function OpenErasuresCard({ orgId, site }: { orgId?: number; site: ErasureSite }) {
  const t = pagesReportHealth.openErasures;
  const client = useQueryClient();
  const queryKey = ["open-erasures", orgId, site.id];
  const open = useInfiniteQuery({
    queryKey,
    queryFn: ({ pageParam, signal }) =>
      privateRequest<OpenErasures>("GET", `/api/private/sites/${site.id}/erasures${pageParam ? `?cursor=${encodeURIComponent(pageParam)}` : ""}`, { orgId, signal }),
    initialPageParam: "",
    getNextPageParam: (last) => last.next_cursor ?? undefined,
    select: (result) => result.pages.flatMap((page) => page.data),
    refetchInterval: 60_000,
  });
  const items = open.data ?? [];
  const { list, loadMore, loadMoreError, listError } = useLoadMore<HTMLOListElement>(open, items.length, String(site.id));
  const [queued, setQueued] = useState("");
  const retried = useRef<HTMLElement | null>(null);
  const retry = useMutation({
    mutationFn: (id: number) => privateRequest("POST", `/api/private/erasures/${id}/retry`, { orgId }),
    onMutate: () => setQueued(""),
    onSuccess: (_, id) => {
      setQueued(t.queued(id));
      // The button goes with the state, so its row takes the focus.
      if (retried.current?.contains(document.activeElement)) retried.current.focus();
    },
    onSettled: () => client.invalidateQueries({ queryKey }),
  });

  const error = listError ?? retry.error;
  if (items.length === 0) {
    return listError ? <p role="alert" className="text-sm text-destructive">{t.loadFailed(site.name)} {listError.message}</p> : null;
  }
  const heading = `open-erasures-${site.id}`;
  return (
    <section aria-labelledby={heading} className="flex flex-col gap-3 rounded-lg bg-card p-5">
      <div>
        <h2 id={heading} className="text-lg font-semibold">{t.title(site.name)}</h2>
        <p className="text-sm text-muted-foreground">{t.description}</p>
        <OtherZone className="mt-1" timeZone={site.timezone} />
      </div>
      <p role="status" className="sr-only">{queued}</p>
      {error ? <p role="alert" className="text-sm text-destructive">{error.message}</p> : null}
      <ol ref={list} aria-labelledby={heading} className="flex flex-col gap-3">
        {items.map((item) => (
          <li key={item.id} tabIndex={-1} className="flex flex-col gap-2 rounded-md border border-border p-4 text-sm outline-none focus-visible:ring-[3px] focus-visible:ring-ring/50">
            <div className="flex flex-wrap items-center gap-2">
              <h3 className="font-medium">{t.number(item.id)}</h3>
              <Badge variant={item.status === "failed" ? "destructive" : "secondary"}>{t.statuses[item.status]}</Badge>
            </div>
            <dl className="grid gap-x-4 gap-y-1 sm:grid-cols-[auto_minmax(0,1fr)]">
              <Row label={t.requested}><Time value={item.requested_at} zone={site.timezone} /></Row>
              <Row label={t.lastAttempt}>{item.last_attempt_at ? <Time value={item.last_attempt_at} zone={site.timezone} /> : t.none}</Row>
              <Row label={t.nextAttempt}><NextAttempt item={item} zone={site.timezone} /></Row>
              <Row label={t.left}>{left(item)}</Row>
            </dl>
            {item.last_error ? <p className="break-words">{item.last_error}</p> : null}
            {item.status === "failed" ? (
              <Button
                type="button"
                variant="outline"
                className="self-start max-sm:min-h-11"
                aria-label={t.retryNumber(item.id)}
                aria-disabled={retry.isPending}
                onClick={(event) => {
                  if (retry.isPending) return;
                  retried.current = event.currentTarget.closest("li");
                  retry.mutate(item.id);
                }}
              >
                {t.retry}
              </Button>
            ) : null}
          </li>
        ))}
      </ol>
      {loadMoreError ? <p role="alert" className="text-sm text-destructive">{loadMoreError.message}</p> : null}
      {open.hasNextPage ? (
        <Button type="button" variant="outline" className="self-start max-sm:min-h-11" aria-disabled={open.isFetchingNextPage} onClick={() => void loadMore()}>
          {open.isFetchingNextPage ? t.loadingMore : t.loadMore}
        </Button>
      ) : null}
    </section>
  );
}

function Row({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <>
      <dt className="text-muted-foreground">{label}</dt>
      <dd>{children}</dd>
    </>
  );
}

function Time({ value, zone }: { value: string; zone: string }) {
  return <time dateTime={value}>{formatInZone(new Date(value), zone)}</time>;
}

function NextAttempt({ item, zone }: { item: OpenErasure; zone: string }) {
  const t = pagesReportHealth.openErasures;
  if (item.status === "failed") return t.afterRetry;
  if (item.status === "running") return t.now;
  return item.next_attempt_at ? <Time value={item.next_attempt_at} zone={zone} /> : t.soon;
}

function left({ left }: OpenErasure): string {
  const t = pagesReportHealth.openErasures;
  const parts = [
    left.profile_and_visits ? t.profileAndVisits : "",
    left.recordings > 0 ? t.recordings(left.recordings) : "",
    left.linked_app === "not_started" ? t.linkedAppNotStarted : left.linked_app === "started" ? t.linkedAppStarted : "",
  ].filter(Boolean);
  return parts.length > 0 ? parts.join("; ") : t.lastCheck;
}
