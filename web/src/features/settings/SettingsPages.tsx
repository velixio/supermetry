import { pagesSettingsSite } from "@/messages/pagesSettingsSite";
import type { SiteSnippet } from './installRecipes'
import { ConfirmDangerDialog } from "@/components/ConfirmDangerDialog";
import { ErrorState } from '@/components/ErrorState'
import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { RefusedHosts } from "@/features/sites/RefusedHosts";
import type { TrackingPolicy } from "@/features/sites/types";
import { useRef, useState, type FormEvent, type ReactNode } from "react";
import { copyWithToast } from "@/lib/copyWithToast";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ExternalLinkIcon } from "lucide-react";

import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Badge } from "@/components/ui/badge";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Field,
  FieldDescription,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import type { Me } from "@/lib/me";
import { fmt } from "@/lib/format";
import { en } from "@/messages/en";

import { privateRequest, type ListResponse } from "./privateApi";
import { InstallGuide, SiteIconSettings, installationStatusInterval } from "./SiteSettings";
import { ProfilesSettings } from "./ProfilesSettings";
import { LabelTip } from "./LabelTip";
import type { Role } from "@/components/Sidebar";
import { AuditActor, type ActorOfEntry } from '@/components/AuditActor'
import { AuditTarget, type KnownNames } from '@/components/AuditTarget'
import { OtherZone } from '@/components/TimesIn'
import { lowersRetention, retentionOptions, retentionPolicy, useInstanceConfig } from '@/lib/instanceConfig'
import { retentionLabel } from '@/features/sites/SiteForm'
import { TimezoneSelect } from '@/features/sites/TimezoneSelect'
import { nativeSelectClass } from '@/lib/nativeSelect'
import { AppLinkSetting } from './AppLinkSetting'
import { uiFlows } from '@/messages/uiFlows'
import { toastError } from "@/lib/toastError";
import { ApiProblem } from '@/lib/apiProblem'
import { isReauthRequired } from '@/lib/reauth'
import { detailRetention } from '@/messages/detailRetention'
import { DetailRetentionSettings, mustConfirmRemoval, PointList, useSettingReauth } from './DetailRetentionSettings'
import { detailRemovalKey, removalPoints, type RetentionSite } from './detailRemoval'

type Site = Pick<RetentionSite, 'is_demo' | 'detail_retention' | 'detail_removal_starts_at' | 'detail_available_from'> & {
  id: number;
  kind?: string;
  public_id: string;
  slug?: string;
  name: string;
  allowed_hosts: string[];
  timezone: string;
  retention_days: number;
  profiles_enabled: boolean;
  tracking_policy?: TrackingPolicy;
  install_status?: "waiting" | "receiving" | "quiet";
  last_seen_at?: string | null;
  icon_url?: string;
  revenue_currency?: string;
  revenue_currency_state: "unconfigured" | "configured" | "conflict";
};

type Share = {
  id: number;
  password_protected: boolean;
  expires_at?: string | null;
  revoked_at?: string;
  created_at?: string;
  config?: ShareConfig;
};
type ShareSection = "kpis" | "chart" | "pages" | "sources" | "locations" | "devices" | "where" | "weekly_rhythm" | "goals";
type ShareConfig = {
  show_goal_names?: boolean;
  sections: ShareSection[];
  filters: { dimension: string; operator: "is"; values: string[] }[];
  segment_id?: number;
  date: { mode: "rolling" | "fixed"; days?: number; from?: string; to?: string; max_days: number };
  theme: "light" | "dark" | "system";
  embed: { enabled: boolean; allowed_origins: string[]; confirm_wildcard: boolean };
};
type SavedSegment = { id: number; name: string };
// Labels are in pagesSettingsSite.shares.sections, read when rendering.
const shareSectionOptions: { value: ShareSection & keyof typeof pagesSettingsSite.shares.sections }[] = [
  { value: "kpis" }, { value: "chart" },
  { value: "pages" }, { value: "sources" },
  { value: "locations" }, { value: "devices" },
  { value: "where" }, { value: "weekly_rhythm" },
  { value: "goals" },
];
type AuditEntry = {
  id: number;
  action: string;
  target_type: string;
  target_id: number;
  created_at: string;
  metadata?: Record<string, unknown> | null;
} & ActorOfEntry;

type AuditChange = { setting: string; old: unknown; new: unknown };

/** The changes of an entry. The metadata of an entry can have any form, so other values are left out. */
function auditChanges(changes: unknown): AuditChange[] {
  if (!Array.isArray(changes)) return [];
  return changes.filter((change): change is AuditChange => typeof change?.setting === "string");
}

const shownItems = 3;
const shownLength = 120;

/** The value as JSON. The short form has the first items of a list, says how many are left out, and cuts long text. */
function auditValue(value: unknown, short: boolean): string {
  if (!short) return JSON.stringify(value) ?? "–";
  if (Array.isArray(value) && value.length > shownItems) {
    const first = value.slice(0, shownItems).map((item) => auditValue(item, true)).join(",");
    return `[${first}, … ${pagesSettingsSite.audit.more(value.length - shownItems)}]`;
  }
  const text = JSON.stringify(value) ?? "–";
  return text.length > shownLength ? `${text.slice(0, shownLength)}…` : text;
}

function AuditChangeLine({ change }: { change: AuditChange }) {
  const [open, setOpen] = useState(false);
  const t = pagesSettingsSite.audit;
  const text = (short: boolean) => `${change.setting}: ${auditValue(change.old, short)} → ${auditValue(change.new, short)}`;
  const long = text(true) !== text(false);
  return (
    <div className="text-muted-foreground">
      <div dir="ltr" tabIndex={open ? 0 : undefined} className={`break-all rtl:text-end ${open ? "max-h-60 overflow-y-auto" : ""}`}>
        {text(!open)}
      </div>
      {long ? (
        <Button type="button" variant="link" size="sm" className="h-auto min-h-6 p-0 text-start whitespace-normal wrap-anywhere" aria-expanded={open} onClick={() => setOpen(!open)}>
          {open ? t.showLess(change.setting) : t.showAll(change.setting)}
        </Button>
      ) : null}
    </div>
  );
}

function Page({
  title,
  description,
  children,
}: {
  title: string;
  description?: string;
  children: ReactNode;
}) {
  return (
    <PageContainer width="narrow">
      <PageHeader title={title} description={description} />
      {children}
    </PageContainer>
  );
}

function Surface({ children }: { children: ReactNode }) {
  return (
    <section className="flex flex-col gap-3 rounded-lg bg-card p-4 text-card-foreground">
      {children}
    </section>
  );
}

function Message({ error }: { error: Error | null }) {
  return error ? (
    <p role="alert" className="text-sm text-destructive">
      {error.message}
    </p>
  ) : null;
}

export function SiteGeneralPage({
  siteId,
  orgId,
  role,
  onSlugChange,
}: {
  siteId: number;
  orgId: number;
  role: Role;
  /** Called after a save changed the slug, so the page can move to the new URL. */
  onSlugChange?: (slug: string) => void;
}) {
  const queryClient = useQueryClient();
  const site = useQuery({
    queryKey: ["site", siteId],
    queryFn: () =>
      privateRequest<Site>("GET", `/api/private/sites/${siteId}`, { orgId }),
  });
  // The server asks for a recent sign-in when a shorter period lets details be deleted.
  const { withReauth, reauthDialog } = useSettingReauth();
  const save = useMutation({
    mutationFn: (body: Record<string, unknown>) =>
      withReauth(() => privateRequest<Site>("PATCH", `/api/private/sites/${siteId}`, {
        orgId,
        body,
      })),
    onError: async (error, body) => {
      if (!mustConfirmRemoval(error)) return;
      // Somebody has changed the project since this page was loaded: ask with what the change means now.
      const { data: now, isError } = await site.refetch();
      if (!now || isError) return;
      setChanged(now.retention_days);
      const next = question(body, now);
      // Not shorter any more: the form has the new state, and the person decides again.
      if (!next.lowers) return;
      setPending(next);
      setAsks((count) => count + 1);
      setAsking(true);
    },
    onSuccess: (value) => {
      setChanged(undefined);
      void queryClient.invalidateQueries({ queryKey: detailRemovalKey(siteId) });
      const previous = queryClient.getQueryData<Site>(["site", siteId])?.slug;
      queryClient.setQueryData(["site", siteId], value);
      queryClient.setQueryData<Me>(["me"], (me) => me && {
        ...me,
        memberships: me.memberships.map((membership) => membership.org.id === orgId ? {
          ...membership,
          sites: membership.sites.map((project) => project.id === siteId
            ? { ...project, name: value.name, timezone: value.timezone, slug: value.slug ?? project.slug }
            : project),
        } : membership),
      });
      if (value.slug && previous && value.slug !== previous) {
        void queryClient.invalidateQueries({ queryKey: ["me"] });
        onSlugChange?.(value.slug);
      }
    },
  });
  const config = useInstanceConfig();
  const policy = retentionPolicy(config.data);
  const isApp = site.data?.kind === "app";
  // A save that needs a question. One dialog names everything that cannot be undone: a second dialog after the first
  // would open with its button under the pointer, and a double click would confirm it unread.
  const [pending, setPending] = useState<{ body: Record<string, unknown>; currency: string; lowers: boolean; removes: boolean } | null>(null);
  const [asking, setAsking] = useState(false);
  const [changed, setChanged] = useState<number>();
  // Another question is another dialog, which begins at its top: on a phone the person has scrolled down to the button.
  const [asks, setAsks] = useState(0);
  // A confirmation is for the period that the page has when it asks, also if the project gets another one before the answer.
  function question(values: Record<string, unknown>, now: Site | undefined) {
    const body = { ...values };
    delete body.confirm_detail_removal;
    delete body.seen_retention_days;
    const lowers = now !== undefined && lowersRetention(now.retention_days, Number(body.retention_days));
    const removes = lowers && now.detail_retention === "totals";
    if (removes) Object.assign(body, { confirm_detail_removal: true, seen_retention_days: now.retention_days });
    return { body, currency: String(body.revenue_currency ?? ""), lowers, removes };
  }
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const data = new FormData(event.currentTarget);
    const revenueCurrency = String(data.get("revenue_currency") ?? "")
      .trim()
      .toUpperCase();
    const body: Record<string, unknown> = {
      name: String(data.get("name") ?? ""),
      ...(data.get("slug") !== null ? { slug: String(data.get("slug")).trim() } : {}),
      hosts: String(data.get("hosts") ?? "")
        .split(",")
        .map((host) => host.trim())
        .filter(Boolean),
      timezone: String(data.get("timezone") ?? ""),
      retention_days: Number(data.get("retention")),
      ...(revenueCurrency ? { revenue_currency: revenueCurrency } : {}),
    };
    setChanged(undefined);
    const next = question(body, site.data);
    if (!next.currency && !next.lowers) {
      save.mutate(next.body);
      return;
    }
    setPending(next);
    setAsks((count) => count + 1);
    setAsking(true);
  }
  const pendingDays = Number(pending?.body.retention_days ?? 0);
  const both = Boolean(pending?.currency) && pending?.lowers === true;
  // While only totals are kept, a shorter period deletes details. That is not for editors.
  const shortest = site.data?.detail_retention === "totals" && role !== "owner" && role !== "admin" ? site.data.retention_days : undefined;
  const changedNote = changed === undefined ? [] : [detailRetention.changedMeanwhile(retentionLabel(changed))];
  const saveError = save.error && !isReauthRequired(save.error) && !asking && !(changed !== undefined && mustConfirmRemoval(save.error)) ? save.error : null;
  return (
    <Page title={pagesSettingsSite.general.title}>
      <Surface>
        {site.data ? (
          <>
            {isApp ? null : (
              <SiteIconSettings
                iconUrl={site.data.icon_url}
                name={site.data.name}
                orgId={orgId}
                role={role}
                siteId={siteId}
              />
            )}
            <form className="flex max-w-2xl flex-col gap-3" onSubmit={submit}>
              <FieldGroup className="gap-3">
                <Field>
                  <FieldLabel htmlFor="site-name">{pagesSettingsSite.general.name}</FieldLabel>
                  <Input
                    id="site-name"
                    name="name"
                    defaultValue={site.data.name}
                  />
                </Field>
                {site.data.slug !== undefined ? (
                  <Field>
                    <LabelTip htmlFor="site-slug" tip={pagesSettingsSite.general.slugTip}>{pagesSettingsSite.general.slug}</LabelTip>
                    <Input
                      id="site-slug"
                      name="slug"
                      defaultValue={site.data.slug}
                      pattern="[a-z0-9]+(-[a-z0-9]+)*"
                      maxLength={63}
                      autoCapitalize="none"
                      spellCheck={false}
                    />
                  </Field>
                ) : null}
                {isApp ? null : <RevenueCurrencySettings site={site.data} role={role} />}
                {isApp ? null : <Field>
                  <LabelTip htmlFor="site-hosts" tip={<>{pagesSettingsSite.general.hostsTip}{config.data?.managed === true ? ` ${uiFlows.site.domainHintManaged}` : ""}</>}>{pagesSettingsSite.general.hosts}</LabelTip>
                  <Input
                    id="site-hosts"
                    name="hosts"
                    autoComplete="off"
                    autoCapitalize="none"
                    spellCheck={false}
                    defaultValue={site.data.allowed_hosts.join(", ")}
                  />
                </Field>}
                <TimezoneSelect key={site.data.timezone} defaultValue={site.data.timezone} tip={uiFlows.site.timezoneHint} />
                <Field>
                  <LabelTip htmlFor="site-retention" tip={uiFlows.site.retentionHint}>{uiFlows.site.retention}</LabelTip>
                  <select
                    id="site-retention"
                    name="retention"
                    defaultValue={site.data.retention_days}
                    className={nativeSelectClass}
                    aria-describedby={shortest === undefined ? undefined : "site-retention-role"}
                  >
                    {retentionOptions(policy, site.data.retention_days).map((days) => (
                      <option key={days} value={days} disabled={shortest !== undefined && lowersRetention(shortest, days)}>{retentionLabel(days)}</option>
                    ))}
                  </select>
                  {shortest === undefined ? null : <FieldDescription id="site-retention-role">{detailRetention.periodOwnerOnly}</FieldDescription>}
                </Field>
                {isApp ? null : (
                  <ProfilesSettings
                    enabled={site.data.profiles_enabled}
                    policy={site.data.tracking_policy}
                    role={role}
                    onChange={(profiles_enabled) => save.mutate({ profiles_enabled })}
                  />
                )}
              </FieldGroup>
              <Message error={saveError} />
              {changed !== undefined && !asking && !save.isPending ? <p role="alert" className="text-sm">{detailRetention.changedMeanwhile(retentionLabel(changed))}</p> : null}
              {save.isSuccess && !save.isPending ? (
                <p role="status" className="text-sm text-muted-foreground">{uiFlows.site.saved}</p>
              ) : null}
              <Button
                className="self-start"
                disabled={save.isPending}
                type="submit"
              >
                {save.isPending ? uiFlows.common.saving : pagesSettingsSite.general.save}
              </Button>
            </form>
            <AlertDialog open={asking} onOpenChange={setAsking}>
              <AlertDialogContent key={asks}>
                <AlertDialogHeader>
                  <AlertDialogTitle>
                    {both ? uiFlows.site.bothTitle : pending?.lowers ? uiFlows.site.lowerTitle(pendingDays) : uiFlows.site.currencyTitle(pending?.currency ?? "")}
                  </AlertDialogTitle>
                  {pending?.removes ? (
                    <AlertDialogDescription asChild>
                      <PointList points={[...changedNote, ...(pending.currency ? [uiFlows.site.bothCurrency(pending.currency)] : []), detailRetention.confirm.shorten(pendingDays), ...removalPoints(pendingDays)]} />
                    </AlertDialogDescription>
                  ) : both || changedNote.length > 0 ? (
                    <AlertDialogDescription asChild>
                      <ul className="flex list-disc flex-col gap-2 ps-5 text-start">
                        {changedNote.map((note) => <li key={note}>{note}</li>)}
                        {pending?.currency ? <li>{uiFlows.site.bothCurrency(pending.currency)}</li> : null}
                        <li>{uiFlows.site.bothRetention(pendingDays)}</li>
                      </ul>
                    </AlertDialogDescription>
                  ) : <AlertDialogDescription>{pending?.lowers ? uiFlows.site.lowerBody(pendingDays) : uiFlows.site.currencyBody}</AlertDialogDescription>}
                </AlertDialogHeader>
                <AlertDialogFooter>
                  <AlertDialogCancel>{uiFlows.common.cancel}</AlertDialogCancel>
                  <AlertDialogAction
                    variant={pending?.lowers ? "destructive" : "default"}
                    onClick={() => { if (asking && pending) save.mutate(pending.body); }}
                  >
                    {both ? uiFlows.site.bothConfirm : pending?.lowers ? uiFlows.site.lowerConfirm : uiFlows.site.currencyConfirm(pending?.currency ?? "")}
                  </AlertDialogAction>
                </AlertDialogFooter>
              </AlertDialogContent>
            </AlertDialog>
            {reauthDialog}
            {site.data.kind === "web" && (role === "owner" || role === "admin") ? (
              <div className="max-w-2xl">
                <AppLinkSetting orgId={orgId} siteId={siteId} />
              </div>
            ) : null}
          </>
        ) : site.isError ? (
          <ErrorState detail={site.error.message} onRetry={() => void site.refetch()} />
        ) : (
          <p role="status" className="text-sm text-muted-foreground">
            {pagesSettingsSite.general.loading}
          </p>
        )}
      </Surface>
      {site.data ? <Surface><DetailRetentionSettings site={site.data} orgId={orgId} role={role} /></Surface> : null}
    </Page>
  );
}

export function RevenueCurrencySettings({ site, role }: { site: Site; role: Role }) {
  if (site.revenue_currency_state === "conflict") {
    return (
      <div role="alert" className="rounded-md bg-muted/50 p-3 text-sm">
        <strong className="text-destructive">{pagesSettingsSite.revenue.pausedTitle}</strong> {pagesSettingsSite.revenue.pausedBody}
      </div>
    );
  }
  if (site.revenue_currency_state === "configured") {
    return (
      <Field>
        <LabelTip htmlFor="site-revenue-currency" tip={pagesSettingsSite.revenue.permanentTip}>{pagesSettingsSite.revenue.currency}</LabelTip>
        <Input id="site-revenue-currency" value={site.revenue_currency ?? ""} readOnly />
      </Field>
    );
  }
  const allowed = role === "owner" || role === "admin";
  return (
    <Field>
      <LabelTip htmlFor="site-revenue-currency" tip={allowed ? pagesSettingsSite.revenue.chooseTip : pagesSettingsSite.revenue.unauthorizedTip}>{uiFlows.site.currency}</LabelTip>
      <Input
        id="site-revenue-currency"
        name="revenue_currency"
        maxLength={3}
        pattern="[A-Za-z]{3}"
        placeholder="USD"
        disabled={!allowed}
      />
    </Field>
  );
}

export function InstallationPage({
  siteId,
  publicId,
  orgId,
  isDemo = false,
  dashboardHref,
  domainsHref,
  canEdit = false,
}: {
  siteId: number;
  publicId: string;
  orgId: number;
  isDemo?: boolean;
  dashboardHref?: string;
  domainsHref?: string;
  /** May change the allowed domains, and so see which hosts were refused. */
  canEdit?: boolean;
}) {
  const status = useQuery({
    queryKey: ["tracking-status", siteId],
    queryFn: () =>
      privateRequest<Site>("GET", `/api/private/sites/${siteId}`, { orgId }),
    refetchInterval: (query) => installationStatusInterval(query.state.data?.install_status),
    enabled: !isDemo,
  });
  const config = useInstanceConfig();
  const snippet = useQuery({
    queryKey: ["site-snippet", orgId, siteId],
    queryFn: () =>
      privateRequest<SiteSnippet>("GET", `/api/private/sites/${siteId}/snippet`, { orgId }),
    enabled: !isDemo,
  });
  return (
    <Page title={pagesSettingsSite.installation.title}>
      <Surface>
        {isDemo ? (
          <Alert>
            <AlertTitle>{pagesSettingsSite.installation.demoTitle}</AlertTitle>
            <AlertDescription>{pagesSettingsSite.installation.demoBody}</AlertDescription>
          </Alert>
        ) : <InstallGuide
          publicId={publicId}
          allowedHosts={status.data?.allowed_hosts}
          snippet={snippet.data?.snippet}
          paths={snippet.data}
          fullSnippet={snippet.data?.full_snippet}
          installStatus={status.data?.install_status}
          lastSeenAt={status.data?.last_seen_at}
          revenueCurrency={status.data?.revenue_currency}
          dashboardHref={dashboardHref}
          domainsHref={domainsHref}
          snippetLoading={snippet.isPending}
          snippetFailed={snippet.isError}
          onRetrySnippet={() => void snippet.refetch()}
          managed={config.data?.managed === true}
          refusedHosts={canEdit ? <RefusedHosts orgId={orgId} siteId={siteId} waiting={status.data?.install_status === "waiting"} /> : undefined}
          verify={async () => {
            const result = await status.refetch();
            return { status: result.data?.install_status, lastSeenAt: result.data?.last_seen_at };
          }}
        />}
      </Surface>
    </Page>
  );
}

function GoalNamesSwitch({ linkId, checked, disabled, onChange }: {
  linkId?: number;
  checked: boolean;
  disabled?: boolean;
  onChange: (checked: boolean) => void;
}) {
  const m = pagesSettingsSite.shares;
  const id = `share-goal-names-${linkId ?? "new"}`;
  return (
    <Field>
      <div className="flex items-center gap-2">
        <Switch
          id={id}
          checked={checked}
          disabled={disabled}
          onCheckedChange={onChange}
          aria-describedby={`${id}-hint`}
        />
        <FieldLabel className="min-h-9" htmlFor={id}>
          {m.showGoalNames}
          {linkId !== undefined && <span className="sr-only">{m.link(linkId)}</span>}
        </FieldLabel>
      </div>
      <FieldDescription id={`${id}-hint`}>{m.goalNamesHint}</FieldDescription>
    </Field>
  );
}

export function SharesPage({
  siteId,
  orgId,
  timezone,
}: {
  siteId: number;
  orgId: number;
  /** Zone of the project. */
  timezone: string;
}) {
  const queryClient = useQueryClient();
  const [createdLink, setCreatedLink] = useState("");
  const [createdId, setCreatedId] = useState<number>();
  const [expiresInDays, setExpiresInDays] = useState<number | null>(90);
  const [sections, setSections] = useState<ShareSection[]>(
    shareSectionOptions.map(({ value }) => value),
  );
  const [theme, setTheme] = useState<ShareConfig["theme"]>("system");
  const [dateMode, setDateMode] = useState<"rolling" | "fixed">("rolling");
  const [rollingDays, setRollingDays] = useState(30);
  const [maxDays, setMaxDays] = useState(30);
  const [fixedFrom, setFixedFrom] = useState("");
  const [fixedTo, setFixedTo] = useState("");
  const [country, setCountry] = useState("");
  const [segmentId, setSegmentId] = useState<number | null>(null);
  const [showGoalNames, setShowGoalNames] = useState(false);
  const [embedding, setEmbedding] = useState(false);
  const [allowedOrigins, setAllowedOrigins] = useState("");
  const [confirmWildcard, setConfirmWildcard] = useState(false);
  const key = ["shares", siteId];
  const shares = useQuery({
    queryKey: key,
    queryFn: () =>
      privateRequest<ListResponse<Share>>(
        "GET",
        `/api/private/sites/${siteId}/shares`,
        { orgId },
      ),
  });
  const segments = useQuery({
    queryKey: ["segments", siteId, "share-composer"],
    queryFn: () =>
      privateRequest<SavedSegment[]>(
        "GET",
        `/api/private/sites/${siteId}/segments`,
        { orgId },
      ),
  });
  const create = useMutation({
    mutationFn: ({ password, expiresInDays, config }: { password: string; expiresInDays: number | null; config: ShareConfig }) =>
      privateRequest<{ slug: string; share?: Share }>(
        "POST",
        `/api/private/sites/${siteId}/shares`,
        { orgId, body: { password, expires_in_days: expiresInDays, config } },
      ),
    onSuccess: (data) => {
      setCreatedLink(`${window.location.origin}/share/${data.slug}`);
      setCreatedId(data.share?.id);
      setShowGoalNames(false);
      void queryClient.invalidateQueries({ queryKey: key });
    },
  });
  const revoke = useMutation({
    mutationFn: (id: number) =>
      privateRequest<void>(
        "DELETE",
        `/api/private/sites/${siteId}/shares/${id}`,
        { orgId },
      ),
    onSuccess: (_, id) => {
      // Its address is of no use any more.
      if (id === createdId) setCreatedLink("");
      return queryClient.invalidateQueries({ queryKey: key });
    },
  });
  const savingGoalNames = useRef(new Set<number>());
  const changeGoalNames = useMutation({
    mutationFn: ({ id, show }: { id: number; show: boolean }) =>
      privateRequest<void>(
        "PATCH",
        `/api/private/sites/${siteId}/shares/${id}`,
        { orgId, body: { show_goal_names: show } },
      ),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: key }),
    onError: toastError,
    onSettled: (_, __, { id }) => {
      savingGoalNames.current.delete(id);
    },
  });
  const extend = useMutation({
    mutationFn: (id: number) =>
      privateRequest<void>(
        "PATCH",
        `/api/private/sites/${siteId}/shares/${id}`,
        { orgId, body: { expires_in_days: 90 } },
      ),
    onSuccess: () => void queryClient.invalidateQueries({ queryKey: key }),
    onError: toastError,
  });
  const origins = allowedOrigins
    .split(/[\n,]/)
    .map((origin) => origin.trim())
    .filter(Boolean);
  const canCreate = sections.length > 0 && (!embedding || origins.length > 0 || confirmWildcard);
  const m = pagesSettingsSite.shares;
  return (
    <Page title={m.title}>
      <div className="grid gap-3 lg:grid-cols-[minmax(0,1fr)_minmax(18rem,0.75fr)]">
      <Surface>
        <form
          onSubmit={(event) => {
            event.preventDefault();
            const date = dateMode === "rolling"
              ? { mode: "rolling" as const, days: rollingDays, max_days: maxDays }
              : { mode: "fixed" as const, from: fixedFrom, to: fixedTo, max_days: maxDays };
            create.mutate({
              password: String(new FormData(event.currentTarget).get("password") ?? ""),
              expiresInDays,
              config: {
                sections,
                show_goal_names: showGoalNames,
                filters: segmentId === null && country.trim()
                  ? [{ dimension: "country", operator: "is", values: [country.trim().toUpperCase()] }]
                  : [],
                ...(segmentId === null ? {} : { segment_id: segmentId }),
                date,
                theme,
                embed: { enabled: embedding, allowed_origins: origins, confirm_wildcard: confirmWildcard },
              },
            });
          }}
        >
		  <FieldGroup>
			<FieldSet>
			  <FieldLegend>{en.shares.content}</FieldLegend>
			  {/* One column where two would cut a long word, such as the German "Wochenrhythmus". */}
			  <div className="grid grid-cols-[repeat(auto-fill,minmax(min(9.5rem,100%),1fr))] gap-3 sm:grid-cols-3">
				{shareSectionOptions.map((section) => (
				  <label className="flex min-h-9 items-center gap-2 rounded-md bg-muted/40 px-3 text-sm max-sm:min-h-11" key={section.value}>
					<Checkbox
					  checked={sections.includes(section.value)}
					  onCheckedChange={(checked) => setSections((current) => checked
						? [...current, section.value]
						: current.filter((value) => value !== section.value))}
					/>
					<span className="min-w-0 wrap-anywhere">{m.sections[section.value]}</span>
				  </label>
				))}
			  </div>
			</FieldSet>
			<GoalNamesSwitch checked={showGoalNames} onChange={setShowGoalNames} />
			<div className="grid gap-4 sm:grid-cols-2">
			  <Field>
				<FieldLabel htmlFor="share-theme">{m.theme}</FieldLabel>
				<Select value={theme} onValueChange={(value) => setTheme(value as ShareConfig["theme"])}>
				  <SelectTrigger id="share-theme" className="max-sm:min-h-11"><SelectValue /></SelectTrigger>
				  <SelectContent><SelectGroup>
					<SelectItem value="system">{m.themes.system}</SelectItem>
					<SelectItem value="light">{m.themes.light}</SelectItem>
					<SelectItem value="dark">{m.themes.dark}</SelectItem>
				  </SelectGroup></SelectContent>
				</Select>
			  </Field>
			  <Field>
				<FieldLabel htmlFor="share-date-mode">{m.dateRange}</FieldLabel>
				<Select value={dateMode} onValueChange={(value) => setDateMode(value as "rolling" | "fixed")}>
				  <SelectTrigger id="share-date-mode" className="max-sm:min-h-11"><SelectValue /></SelectTrigger>
				  <SelectContent><SelectGroup>
					<SelectItem value="rolling">{m.dateModes.rolling}</SelectItem>
					<SelectItem value="fixed">{m.dateModes.fixed}</SelectItem>
				  </SelectGroup></SelectContent>
				</Select>
			  </Field>
			</div>
			{dateMode === "rolling" ? (
			  <Field>
				<FieldLabel htmlFor="share-days">{m.rollingDays}</FieldLabel>
				<Input id="share-days" className="max-sm:min-h-11" type="number" min={1} max={366} value={rollingDays} onChange={(event) => setRollingDays(Number(event.target.value))} />
			  </Field>
			) : (
			  <div className="grid gap-4 sm:grid-cols-2">
				<Field><FieldLabel htmlFor="share-from">{m.from}</FieldLabel><Input id="share-from" className="max-sm:min-h-11" type="date" required value={fixedFrom} onChange={(event) => setFixedFrom(event.target.value)} /></Field>
				<Field><FieldLabel htmlFor="share-to">{m.to}</FieldLabel><Input id="share-to" className="max-sm:min-h-11" type="date" required value={fixedTo} onChange={(event) => setFixedTo(event.target.value)} /></Field>
			  </div>
			)}
			<Field>
			  <LabelTip htmlFor="share-max-days" tip={m.maxDaysTip}>{m.maxDays}</LabelTip>
			  <Input id="share-max-days" className="max-sm:min-h-11" type="number" min={1} max={366} value={maxDays} onChange={(event) => setMaxDays(Number(event.target.value))} />
			</Field>
			<Field>
			  <LabelTip htmlFor="share-country" tip={m.countryTip}>{m.country}</LabelTip>
			  <Input id="share-country" className="max-sm:min-h-11" maxLength={2} disabled={segmentId !== null} placeholder={m.countryPlaceholder} value={country} onChange={(event) => setCountry(event.target.value)} />
			</Field>
			<Field>
			  <LabelTip htmlFor="share-segment" tip={m.segmentTip}>{m.segment}</LabelTip>
			  <Select value={segmentId === null ? "none" : String(segmentId)} onValueChange={(value) => { setSegmentId(value === "none" ? null : Number(value)); if (value !== "none") setCountry(""); }}>
				<SelectTrigger id="share-segment" className="max-sm:min-h-11"><SelectValue /></SelectTrigger>
				<SelectContent><SelectGroup>
				  <SelectItem value="none">{m.noSegment}</SelectItem>
				  {(Array.isArray(segments.data) ? segments.data : []).map((segment) => <SelectItem value={String(segment.id)} key={segment.id}>{segment.name}</SelectItem>)}
				</SelectGroup></SelectContent>
			  </Select>
			</Field>
			<Field className="rounded-md bg-muted/40 p-3">
			  <div className="flex max-sm:min-h-11 items-center justify-between gap-4">
				<FieldLabel htmlFor="share-embed">{m.allowEmbedding}</FieldLabel>
				<Switch id="share-embed" aria-label={m.allowEmbedding} checked={embedding} onCheckedChange={setEmbedding} />
			  </div>
			  {embedding ? (
				<div className="mt-3 flex flex-col gap-3">
				  <FieldLabel htmlFor="share-origins">{m.allowedOrigins}</FieldLabel>
				  <Textarea id="share-origins" placeholder="https://status.supermetry.com" value={allowedOrigins} onChange={(event) => setAllowedOrigins(event.target.value)} />
				  <label className="flex items-start gap-2 text-sm"><Checkbox checked={confirmWildcard} onCheckedChange={(checked) => setConfirmWildcard(checked === true)} />{m.anyOrigin}</label>
				  {origins.length === 0 && confirmWildcard ? <Alert><AlertTitle>{m.publicEmbedding}</AlertTitle><AlertDescription>{en.shares.wildcardWarning}</AlertDescription></Alert> : null}
				</div>
			  ) : null}
			</Field>
			<Field>
			  <LabelTip htmlFor="share-password" tip={en.auth.passwordPolicy}>{m.password}</LabelTip>
			  <Input id="share-password" name="password" type="password" minLength={6} />
			</Field>
			<Field>
			  <FieldLabel htmlFor="share-expiry">{m.expiry}</FieldLabel>
			  <Select
			    value={expiresInDays === null ? "never" : String(expiresInDays)}
			    onValueChange={(value) => setExpiresInDays(value === "never" ? null : Number(value))}
			  >
			    <SelectTrigger id="share-expiry">
			      <SelectValue />
			    </SelectTrigger>
			    <SelectContent>
			      <SelectGroup>
			        <SelectItem value="never">{m.expiryOptions.never}</SelectItem>
			        <SelectItem value="7">{m.expiryOptions["7"]}</SelectItem>
			        <SelectItem value="30">{m.expiryOptions["30"]}</SelectItem>
			        <SelectItem value="90">{m.expiryOptions["90"]}</SelectItem>
			        <SelectItem value="365">{m.expiryOptions["365"]}</SelectItem>
			      </SelectGroup>
			    </SelectContent>
			  </Select>
			</Field>
			<Button type="submit" disabled={create.isPending || !canCreate}>{m.create}</Button>
			<Message error={create.error} />
		  </FieldGroup>
        </form>
        {createdLink ? (
          <div className="flex flex-wrap items-center gap-2">
            <p className="basis-full text-sm" role="status">{m.shownOnce}</p>
            <a href={createdLink} target="_blank" rel="noopener noreferrer" className="min-w-0 break-all text-sm underline underline-offset-4">{createdLink}</a>
            <Button
              variant="secondary"
              onClick={() => void copyWithToast(createdLink, m.copyLink)}
            >
              {m.copyLink}
            </Button>
            {embedding ? (
              <Button
                variant="secondary"
                onClick={() => void copyWithToast(`<iframe src="${createdLink}" loading="lazy" referrerpolicy="no-referrer" style="width:100%;height:640px;border:0" title="Shared analytics dashboard"></iframe>`, m.copyEmbed)}
              >
                {m.copyEmbed}
              </Button>
            ) : null}
          </div>
        ) : null}
        {shares.data?.data.length ? <OtherZone timeZone={timezone} /> : null}
        <ul className="flex flex-col">
          {shares.data?.data.map((share) => (
            <li
              className="flex flex-wrap items-center justify-between gap-3 py-2"
              key={share.id}
            >
              <div className="flex min-w-0 flex-wrap items-center gap-2">
                <span className="text-sm">
                  {m.link(share.id)}
                  {share.password_protected ? ` · ${m.passwordProtected}` : ""}
                </span>
                {share.config ? <Badge variant="outline">{m.sectionsCount(share.config.sections.length)} · {m.preview.themes[share.config.theme]}</Badge> : null}
                {share.revoked_at ? (
                  <Badge variant="destructive">{m.revoked}</Badge>
                ) : share.expires_at ? (
                  new Date(share.expires_at).getTime() <= Date.now() ? (
                    <Badge variant="destructive">{m.expired}</Badge>
                  ) : (
                    <Badge variant="secondary">{m.expires(fmt.dateTime(share.expires_at, timezone))}</Badge>
                  )
                ) : (
                  <Badge variant="outline">{m.neverExpires}</Badge>
                )}
                {share.created_at ? <span className="text-xs text-muted-foreground">{m.created(fmt.dateTime(share.created_at, timezone))}</span> : null}
              </div>
              <div className="flex gap-2">
                {share.expires_at && !share.revoked_at ? (
                  <Button
                    size="sm"
                    variant="secondary"
                    disabled={extend.isPending}
                    aria-label={m.extendNamed(share.id)}
                    onClick={() => extend.mutate(share.id)}
                  >
                    {m.extend}
                  </Button>
                ) : null}
                {share.revoked_at ? null : (
                  <ConfirmDangerDialog
                    trigger={<Button size="sm" variant="secondary" aria-label={m.revokeNamed(share.id)}>{m.revoke}</Button>}
                    title={m.revokeTitle(share.id)}
                    description={m.revokeBody}
                    confirmLabel={m.revokeConfirm}
                    showError
                    onConfirm={() => revoke.mutateAsync(share.id)}
                  />
                )}
              </div>
              <GoalNamesSwitch
                linkId={share.id}
                checked={share.config?.show_goal_names ?? false}
                disabled={!!share.revoked_at}
                onChange={(show) => {
                  if (savingGoalNames.current.has(share.id)) return;
                  savingGoalNames.current.add(share.id);
                  changeGoalNames.mutate({ id: share.id, show });
                }}
              />
            </li>
          ))}
        </ul>
      </Surface>
      <aside className="h-fit rounded-lg bg-muted/40 p-4 lg:sticky lg:top-17">
        <h2 className="text-sm font-medium">{en.shares.preview}</h2>
        <p className="mt-1 text-sm text-muted-foreground">{m.preview.readOnly} · {dateMode === "rolling" ? m.preview.lastDays(rollingDays) : m.preview.fixedRange(fixedFrom || m.from, fixedTo || m.to)}</p>
        <div className="mt-4 flex flex-wrap gap-2"><Badge variant="secondary">{m.preview.themes[theme]}</Badge>{country ? <Badge variant="secondary">{m.preview.country(country.toUpperCase())}</Badge> : null}{segmentId !== null ? <Badge variant="secondary">{m.segment}</Badge> : null}{embedding ? <Badge variant="secondary">{m.preview.embeddable}</Badge> : null}</div>
        <ul className="mt-5 grid gap-2">
          {shareSectionOptions.filter(({ value }) => sections.includes(value)).map(({ value }) => <li className="rounded-md bg-background px-3 py-2 text-sm" key={value}>{m.sections[value]}</li>)}
        </ul>
        {sections.length === 0 ? <p className="mt-4 text-sm text-destructive">{m.preview.noSections}</p> : null}
      </aside>
      </div>
    </Page>
  );
}

export { InvitationsPage, MembersPage } from './MembersPages';

export { ApiKeysPage } from './keys/ApiKeysPage';

export function AuditPage({ orgId, orgName, sites = [] }: { orgId: number; orgName?: string; sites?: { id: number; name: string }[] }) {
  const [filter, setFilter] = useState("");
  const audit = useQuery({
    queryKey: ["audit", orgId],
    queryFn: () =>
      privateRequest<ListResponse<AuditEntry>>(
        "GET",
        `/api/private/orgs/${orgId}/audit?limit=100`,
        { orgId },
      ),
  });
  // Who may read the audit log may also see the list of members. Without it the number of a user stays.
  const members = useQuery({
    queryKey: ["members", orgId],
    queryFn: () =>
      privateRequest<ListResponse<{ user_id: number; name: string; email: string }>>(
        "GET",
        `/api/private/orgs/${orgId}/members`,
        { orgId },
      ),
    enabled: audit.data?.data.some((entry) => entry.target_type === "user" || entry.target_type === "membership") ?? false,
  });
  const known: KnownNames = {
    site: (id) => sites.find((site) => site.id === id)?.name,
    organization: (id) => (id === orgId ? orgName : undefined),
    user: (id) => {
      const member = members.data?.data.find((item) => item.user_id === id);
      return member?.name || member?.email;
    },
  };
  const entries =
    audit.data?.data.filter((entry) =>
      `${entry.action} ${entry.target_type}`
        .toLowerCase()
        .includes(filter.toLowerCase()),
    ) ?? [];
  return (
    <Page title={pagesSettingsSite.audit.title}>
      <Surface>
        <Input
          aria-label={pagesSettingsSite.audit.filterLabel}
          placeholder={pagesSettingsSite.audit.filterPlaceholder}
          value={filter}
          onChange={(event) => setFilter(event.target.value)}
        />
        {entries.length > 0 ? <OtherZone timeZone="UTC" /> : null}
        <div className="overflow-x-auto" tabIndex={0}>
          {/* In a narrow window the cells of an entry are below each other. The roles keep it a table there. */}
          <table role="table" className="w-full text-start text-sm max-sm:block">
            <thead role="rowgroup" className="max-sm:sr-only">
              <tr role="row">
                <th role="columnheader" className="py-2">{pagesSettingsSite.audit.columns.when}</th>
                <th role="columnheader">{pagesSettingsSite.audit.columns.user}</th>
                <th role="columnheader">{pagesSettingsSite.audit.columns.action}</th>
                <th role="columnheader">{pagesSettingsSite.audit.columns.target}</th>
              </tr>
            </thead>
            <tbody role="rowgroup" className="max-sm:block">
              {entries.map((entry) => (
                <tr key={entry.id} role="row" className="max-sm:block max-sm:py-3">
                  <td role="cell" className="py-3 pe-4 max-sm:block max-sm:p-0 max-sm:text-xs max-sm:text-muted-foreground">
                    {fmt.dateTime(entry.created_at, "UTC")}
                  </td>
                  <td role="cell" className="py-3 pe-4 max-sm:block max-sm:p-0"><AuditActor entry={entry} /></td>
                  <td role="cell" className="py-3 pe-4 max-sm:block max-sm:p-0 max-sm:wrap-anywhere">
                    {entry.action}
                    {auditChanges(entry.metadata?.changes).map((change, i) => <AuditChangeLine key={i} change={change} />)}
                  </td>
                  <td role="cell" className="max-sm:block">
                    <AuditTarget entry={entry} known={known} />
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </Surface>
    </Page>
  );
}

export { AccountSessionsPage } from "./AccountSessionsPage";
