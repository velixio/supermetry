import { pagesSettingsTracking } from "@/messages/pagesSettingsTracking";
import { useMemo, useState } from "react";
import { CheckIcon, CopyIcon } from "lucide-react";

import { ErrorState } from "@/components/ErrorState";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { uiFlows } from "@/messages/uiFlows";
import { useCopyStatus } from "./InstallRecipes";

// Fallback used only until the server snippet loads: absolute URL on this origin.
export function trackingSnippet(
  publicId: string,
  origin = window.location.origin,
  full = true,
): string {
  return `<script defer data-site="${publicId}" src="${origin}/js/script${full ? ".full" : ""}.js"></script>`;
}

// Titles, sizes and descriptions are in pagesSettingsTracking.snippet.options, read when rendering.
const scriptOptions = [
  { id: "full", full: true },
  { id: "core", full: false },
] as const;

export function TrackingSnippet({
  publicId,
  snippet: serverSnippet,
  fullSnippet,
  loading = false,
  failed = false,
  onRetry,
}: {
  publicId: string;
  snippet?: string;
  fullSnippet?: string;
  /** While the server snippet loads, hold its space instead of showing a fallback that could be copied. */
  loading?: boolean;
  failed?: boolean;
  onRetry?: () => void;
}) {
  const { copied, copy: copyValue } = useCopyStatus();
  const [full, setFull] = useState(true);
  const m = pagesSettingsTracking.snippet;
  const generatedSnippet = Boolean(
    serverSnippet && fullSnippet && serverSnippet === fullSnippet,
  );
  const snippet = useMemo(
    () =>
      (generatedSnippet ? serverSnippet : full ? fullSnippet : serverSnippet) ??
      trackingSnippet(publicId, window.location.origin, full),
    [full, fullSnippet, generatedSnippet, publicId, serverSnippet],
  );

  async function copy() {
    await copyValue(snippet);
  }

  if (loading && !serverSnippet) {
    return (
      <div className="flex flex-col gap-3" role="status" aria-label={uiFlows.install.loadingSnippet}>
        <Skeleton className="h-10 w-full" />
        <Skeleton className="h-16 w-full" />
        <Skeleton className="h-9 w-48" />
      </div>
    );
  }
  if (failed && !serverSnippet) {
    return <ErrorState detail={uiFlows.install.snippetFailed} onRetry={onRetry} />;
  }

  return (
    <div className="flex flex-col gap-3">
      {generatedSnippet ? (
        <div className="flex flex-col gap-1 text-sm text-muted-foreground">
          <p>{m.generatedNote}</p>
          <p className="text-xs">
            {m.olderSnippet.beforeFirstFile} <code>/js/script.js</code> {m.olderSnippet.betweenFiles} <code>/js/script.full.js</code>{m.olderSnippet.afterSecondFile}
          </p>
        </div>
      ) : (
        <>
          <fieldset className="grid gap-3 sm:grid-cols-2">
            <legend className="mb-2 text-sm font-medium">{m.chooseScript}</legend>
            {scriptOptions.map((option) => (
              <label
                key={option.id}
                className="flex cursor-pointer flex-col gap-2 rounded-lg bg-muted/40 p-3 text-sm has-[:checked]:bg-accent"
              >
                <span className="flex items-center gap-2 font-medium">
                  <input
                    type="radio"
                    name="tracker-script"
                    value={option.id}
                    checked={full === option.full}
                    onChange={() => setFull(option.full)}
                    className="size-4 accent-accent"
                  />
                  {m.options[option.id].title}
                  <span className="ms-auto text-xs font-normal text-muted-foreground">{m.options[option.id].size}</span>
                </span>
                <span className="text-muted-foreground">{m.options[option.id].collects}</span>
              </label>
            ))}
          </fieldset>
          <p className="text-xs text-muted-foreground">
            {m.switchToFull.beforeFirstFile} <code>/js/script.js</code> {m.switchToFull.betweenFiles} <code>/js/script.full.js</code> {m.switchToFull.afterSecondFile}
          </p>
        </>
      )}
      <pre dir="ltr" className="overflow-x-auto rounded-lg bg-muted p-3 text-xs select-all" tabIndex={0}>
        <code>{snippet}</code>
      </pre>
      <div className="flex items-center gap-3">
        <Button type="button" variant="outline" onClick={() => void copy()}>
          {copied === "yes" ? (
            <CheckIcon data-icon="inline-start" />
          ) : (
            <CopyIcon data-icon="inline-start" />
          )}
          {m.copy}
        </Button>
        {copied ? (
          <span role="status" className="text-sm text-muted-foreground">
            {copied === "yes" ? uiFlows.common.copied : m.copyManual}
          </span>
        ) : null}
      </div>
    </div>
  );
}
