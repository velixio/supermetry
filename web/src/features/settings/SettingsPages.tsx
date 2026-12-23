import { pagesSettingsSite } from "@/messages/pagesSettingsSite";
import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import type { TrackingPolicy } from "@/features/sites/types";
import { useState, type FormEvent, type ReactNode } from "react";
import { copyText } from "@/lib/clipboard";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ExternalLinkIcon, KeyRoundIcon, ShieldCheckIcon } from "lucide-react";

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
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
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
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { fmt } from "@/lib/format";
import { en } from "@/messages/en";

import { privateRequest, type ListResponse } from "./privateApi";
import { TotpQr } from "./TotpQr";
import { InstallGuide, SiteIconSettings, installationStatusInterval } from "./SiteSettings";
import { ProfilesSettings } from "./ProfilesSettings";
import { LabelTip } from "./LabelTip";
import type { Role } from "@/components/Sidebar";
import { activeLocale } from '@/lib/i18n/intl'
import { lowersRetention, retentionOptions, retentionPolicy, useInstanceConfig } from '@/lib/instanceConfig'
import { retentionLabel } from '@/features/sites/SiteForm'
import { TimezoneSelect } from '@/features/sites/TimezoneSelect'
import { nativeSelectClass } from '@/lib/nativeSelect'
import { AppLinkSetting } from './AppLinkSetting'
import { uiFlows } from '@/messages/uiFlows'
import { toastError } from "@/lib/toastError";

type Site = {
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

type ApiKey = {
  id?: number;
  ID?: number;
  name?: string;
  Name?: string;
  prefix?: string;
  Prefix?: string;
  scopes?: string[];
  Scopes?: string[];
  site_ids?: number[] | null;
  SiteIDs?: number[] | null;
  created_at?: string;
  CreatedAt?: string;
  expires_at?: string | null;
  ExpiresAt?: string | null;
  last_used_at?: string | null;
  LastUsedAt?: string | null;
  revoked?: boolean;
  Revoked?: boolean;
  revoked_at?: string | null;
  RevokedAt?: string;
};
type Share = {
  id: number;
  password_protected: boolean;
  expires_at?: string | null;
  revoked_at?: string;
  config?: ShareConfig;
};
type ShareSection = "kpis" | "chart" | "pages" | "sources" | "locations" | "devices" | "where" | "weekly_rhythm" | "goals";
type ShareConfig = {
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
type Report = { id: number; cadence: string; last_sent_at?: string };
type AuditEntry = {
  id: number;
  action: string;
  target_type: string;
  target_id: number;
  created_at: string;
};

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
  const save = useMutation({
    mutationFn: (body: Record<string, unknown>) =>
      privateRequest<Site>("PATCH", `/api/private/sites/${siteId}`, {
        orgId,
        body,
      }),
    onSuccess: (value) => {
      const previous = queryClient.getQueryData<Site>(["site", siteId])?.slug;
      queryClient.setQueryData(["site", siteId], value);
      if (value.slug && previous && value.slug !== previous) {
        void queryClient.invalidateQueries({ queryKey: ["me"] });
        onSlugChange?.(value.slug);
      }
    },
  });
  const config = useInstanceConfig();
  const policy = retentionPolicy(config.data);
  const isApp = site.data?.kind === "app";
  const [pendingLower, setPendingLower] = useState<Record<string, unknown> | null>(null);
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
    const current = site.data?.retention_days;
    if (current !== undefined && lowersRetention(current, Number(body.retention_days))) {
      setPendingLower(body);
      return;
    }
    save.mutate(body);
  }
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
                  >
                    {retentionOptions(policy, site.data.retention_days).map((days) => (
                      <option key={days} value={days}>{retentionLabel(days)}</option>
                    ))}
                  </select>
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
              <Message error={save.error} />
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
            <AlertDialog open={pendingLower !== null} onOpenChange={(open) => { if (!open) setPendingLower(null); }}>
              <AlertDialogContent>
                <AlertDialogHeader>
                  <AlertDialogTitle>{uiFlows.site.lowerTitle(Number(pendingLower?.retention_days ?? 0))}</AlertDialogTitle>
                  <AlertDialogDescription>{uiFlows.site.lowerBody(Number(pendingLower?.retention_days ?? 0))}</AlertDialogDescription>
                </AlertDialogHeader>
                <AlertDialogFooter>
                  <AlertDialogCancel>{uiFlows.common.cancel}</AlertDialogCancel>
                  <AlertDialogAction
                    variant="destructive"
                    onClick={() => {
                      if (pendingLower) save.mutate(pendingLower);
                      setPendingLower(null);
                    }}
                  >
                    {uiFlows.site.lowerConfirm}
                  </AlertDialogAction>
                </AlertDialogFooter>
              </AlertDialogContent>
            </AlertDialog>
            {site.data.kind === "web" && (role === "owner" || role === "admin") ? (
              <div className="max-w-2xl">
                <AppLinkSetting orgId={orgId} siteId={siteId} />
              </div>
            ) : null}
          </>
        ) : (
          <p className="text-sm text-muted-foreground">
            {pagesSettingsSite.general.loading}
          </p>
        )}
      </Surface>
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
      <LabelTip htmlFor="site-revenue-currency" tip={allowed ? pagesSettingsSite.revenue.chooseTip : pagesSettingsSite.revenue.unauthorizedTip}>{pagesSettingsSite.revenue.currency}</LabelTip>
      <Input
        id="site-revenue-currency"
        name="revenue_currency"
        maxLength={3}
        pattern="[A-Za-z]{3}"
        placeholder="USD"
        disabled={!allowed}
        required={allowed}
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
}: {
  siteId: number;
  publicId: string;
  orgId: number;
  isDemo?: boolean;
  dashboardHref?: string;
  domainsHref?: string;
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
      privateRequest<{ snippet: string; full_snippet: string }>("GET", `/api/private/sites/${siteId}/snippet`, { orgId }),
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
          snippet={snippet.data?.snippet}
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
          verify={async () => {
            const result = await status.refetch();
            return { status: result.data?.install_status, lastSeenAt: result.data?.last_seen_at };
          }}
        />}
      </Surface>
    </Page>
  );
}

export function SiteLinksPage({
  org,
  site,
  kind,
}: {
  org: string;
  site: string;
  kind: "goals" | "funnels";
}) {
  const m = pagesSettingsSite.links;
  return (
    <Page title={kind === "goals" ? m.goalsTitle : m.funnelsTitle}>
      <Surface>
        <Button asChild className="self-start">
          <Link
            to={kind === "goals" ? "/app/$org/$site/goals" : "/app/$org/$site/funnels"}
            params={{ org, site }}
          >
            {kind === "goals" ? m.openGoals : m.openFunnels}
            <ExternalLinkIcon data-icon="inline-end" />
          </Link>
        </Button>
      </Surface>
    </Page>
  );
}

export function SharesPage({
  siteId,
  orgId,
}: {
  siteId: number;
  orgId: number;
}) {
  const queryClient = useQueryClient();
  const [createdLink, setCreatedLink] = useState("");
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
      privateRequest<{ slug: string }>(
        "POST",
        `/api/private/sites/${siteId}/shares`,
        { orgId, body: { password, expires_in_days: expiresInDays, config } },
      ),
    onSuccess: (data) => {
      setCreatedLink(`${window.location.origin}/share/${data.slug}`);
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
    onSuccess: () => void queryClient.invalidateQueries({ queryKey: key }),
    onError: toastError,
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
			  <div className="grid grid-cols-2 gap-3 sm:grid-cols-3">
				{shareSectionOptions.map((section) => (
				  <label className="flex min-h-9 items-center gap-2 rounded-md bg-muted/40 px-3 text-sm max-sm:min-h-11" key={section.value}>
					<Checkbox
					  checked={sections.includes(section.value)}
					  onCheckedChange={(checked) => setSections((current) => checked
						? [...current, section.value]
						: current.filter((value) => value !== section.value))}
					/>
					{m.sections[section.value]}
				  </label>
				))}
			  </div>
			</FieldSet>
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
            <code className="break-all text-xs">{createdLink}</code>
            <Button
              variant="secondary"
              onClick={() => void copyText(createdLink)}
            >
              {m.copyLink}
            </Button>
            {embedding ? (
              <Button
                variant="secondary"
                onClick={() => void copyText(`<iframe src="${createdLink}" loading="lazy" referrerpolicy="no-referrer" style="width:100%;height:640px;border:0" title="Shared analytics dashboard"></iframe>`)}
              >
                {m.copyEmbed}
              </Button>
            ) : null}
          </div>
        ) : null}
        <ul className="flex flex-col">
          {shares.data?.data.map((share) => (
            <li
              className="flex items-center justify-between gap-3 py-2"
              key={share.id}
            >
              <div className="flex flex-wrap items-center gap-2">
                <span className="text-sm">
                  {m.link(share.id)}
                  {share.password_protected ? ` · ${m.passwordProtected}` : ""}
                </span>
                {share.config ? <Badge variant="outline">{m.sectionsCount(share.config.sections.length)} · {share.config.theme}</Badge> : null}
                {share.expires_at ? (
                  new Date(share.expires_at).getTime() <= Date.now() ? (
                    <Badge variant="destructive">{m.expired}</Badge>
                  ) : (
                    <Badge variant="secondary">{m.expires(fmt.date(share.expires_at, Intl.DateTimeFormat().resolvedOptions().timeZone))}</Badge>
                  )
                ) : (
                  <Badge variant="outline">{m.neverExpires}</Badge>
                )}
              </div>
              <div className="flex gap-2">
                {share.expires_at && !share.revoked_at ? (
                  <Button
                    size="sm"
                    variant="secondary"
                    disabled={extend.isPending}
                    onClick={() => extend.mutate(share.id)}
                  >
                    {m.extend}
                  </Button>
                ) : null}
                <Button
                  size="sm"
                  variant="secondary"
                  disabled={Boolean(share.revoked_at) || revoke.isPending}
                  onClick={() => revoke.mutate(share.id)}
                >
                  {m.revoke}
                </Button>
              </div>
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

export function ReportsPage({
  siteId,
  orgId,
}: {
  siteId: number;
  orgId: number;
}) {
  const queryClient = useQueryClient();
  const key = ["reports", siteId];
  const reports = useQuery({
    queryKey: key,
    queryFn: () =>
      privateRequest<ListResponse<Report>>(
        "GET",
        `/api/private/sites/${siteId}/reports`,
        { orgId },
      ),
  });
  const subscribe = useMutation({
    mutationFn: (cadence: string) =>
      privateRequest<void>("POST", `/api/private/sites/${siteId}/reports`, {
        orgId,
        body: { cadence },
      }),
    onSuccess: () => void queryClient.invalidateQueries({ queryKey: key }),
    onError: toastError,
  });
  const remove = useMutation({
    mutationFn: (id: number) =>
      privateRequest<void>(
        "DELETE",
        `/api/private/sites/${siteId}/reports/${id}`,
        { orgId },
      ),
    onSuccess: () => void queryClient.invalidateQueries({ queryKey: key }),
    onError: toastError,
  });
  return (
    <Page title={pagesSettingsSite.reports.title}>
      <Surface>
        <div className="flex gap-2">
          <Button variant="secondary" onClick={() => subscribe.mutate("weekly")}>
            {pagesSettingsSite.reports.subscribeWeekly}
          </Button>
          <Button variant="secondary" onClick={() => subscribe.mutate("monthly")}>
            {pagesSettingsSite.reports.subscribeMonthly}
          </Button>
        </div>
        <ul className="flex flex-col">
          {reports.data?.data.map((report) => (
            <li
              className="flex items-center justify-between py-2"
              key={report.id}
            >
              <span className="text-sm capitalize">
                {report.cadence}
                {report.last_sent_at
                  ? ` · ${pagesSettingsSite.reports.lastSent(fmt.date(report.last_sent_at, "UTC"))}`
                  : ""}
              </span>
              <Button
                size="sm"
                variant="secondary"
                onClick={() => remove.mutate(report.id)}
              >
                {pagesSettingsSite.reports.unsubscribe}
              </Button>
            </li>
          ))}
        </ul>
      </Surface>
    </Page>
  );
}

export { InvitationsPage, MembersPage } from './MembersPages';

export { ApiKeysPage } from './keys/ApiKeysPage';

export function AuditPage({ orgId }: { orgId: number }) {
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
        <div className="overflow-x-auto" tabIndex={0}>
          <table className="w-full text-start text-sm">
            <thead>
              <tr>
                <th className="py-2">{pagesSettingsSite.audit.columns.when}</th>
                <th>{pagesSettingsSite.audit.columns.action}</th>
                <th>{pagesSettingsSite.audit.columns.target}</th>
              </tr>
            </thead>
            <tbody>
              {entries.map((entry) => (
                <tr key={entry.id}>
                  <td className="py-3 pe-4">
                    {fmt.date(entry.created_at, "UTC")}
                  </td>
                  <td className="pe-4">{entry.action}</td>
                  <td>
                    {entry.target_type} {entry.target_id}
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

export function AccountProfilePage({
  name,
  email,
}: {
  name: string;
  email: string;
}) {
  return (
    <Page
      title={pagesSettingsSite.accountProfile.title}
    >
      <Surface>
        <FieldGroup>
          <Field>
            <FieldLabel>{pagesSettingsSite.accountProfile.name}</FieldLabel>
            <Input value={name} readOnly />
          </Field>
          <Field>
            <FieldLabel>{pagesSettingsSite.accountProfile.email}</FieldLabel>
            <Input value={email} readOnly />
          </Field>
        </FieldGroup>
        <FieldDescription>{pagesSettingsSite.accountProfile.readOnly}</FieldDescription>
      </Surface>
    </Page>
  );
}

export function AccountSecurityPage() {
  const [enrollment, setEnrollment] = useState<{
    url: string;
    recovery_codes: string[];
  } | null>(null);
  const enroll = useMutation({
    mutationFn: () =>
      privateRequest<{ url: string; recovery_codes: string[] }>(
        "POST",
        "/api/private/me/totp",
      ),
    onSuccess: setEnrollment,
  });
  const confirm = useMutation({
    mutationFn: (code: string) =>
      privateRequest<void>("PATCH", "/api/private/me/totp", { body: { code } }),
    onSuccess: () => setEnrollment(null),
  });
  return (
    <Page
      title={pagesSettingsSite.accountSecurity.title}
    >
      <Surface>
        <div className="flex items-center gap-3">
          <ShieldCheckIcon />
          <div>
            <h2 className="font-medium">{pagesSettingsSite.accountSecurity.authenticator}</h2>
            <p className="text-sm text-muted-foreground">{pagesSettingsSite.accountSecurity.qrNote}</p>
          </div>
        </div>
        {enrollment ? (
          <div className="flex flex-col gap-4">
            <TotpQr uri={enrollment.url} />
            <div>
              <p className="text-sm font-medium">{pagesSettingsSite.accountSecurity.recoveryCodes}</p>
              <ul className="grid grid-cols-2 gap-1 font-mono text-xs">
                {enrollment.recovery_codes.map((code) => (
                  <li key={code}>{code}</li>
                ))}
              </ul>
            </div>
            <form
              className="flex gap-2"
              onSubmit={(event) => {
                event.preventDefault();
                confirm.mutate(
                  String(new FormData(event.currentTarget).get("code") ?? ""),
                );
              }}
            >
              <Input
                aria-label={pagesSettingsSite.accountSecurity.code}
                name="code"
                inputMode="numeric"
                required
              />
              <Button type="submit">{pagesSettingsSite.accountSecurity.confirm}</Button>
            </form>
          </div>
        ) : (
          <Button className="self-start" onClick={() => enroll.mutate()}>
            {pagesSettingsSite.accountSecurity.setUp}
          </Button>
        )}
      </Surface>
      <Surface>
        <h2 className="font-medium">{pagesSettingsSite.accountSecurity.password}</h2>
        <p className="text-sm text-muted-foreground">{pagesSettingsSite.accountSecurity.passwordUnavailable}</p>
      </Surface>
    </Page>
  );
}

export { AccountSessionsPage } from "./AccountSessionsPage";
