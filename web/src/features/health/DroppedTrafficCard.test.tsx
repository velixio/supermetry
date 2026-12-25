import "@testing-library/jest-dom/vitest";

import { readFileSync } from "node:fs";

import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, it } from "vitest";

import type { components } from "@/lib/api.gen";
import { pagesReportHealth } from "@/messages/pagesReportHealth";
import { DroppedTrafficCard } from "./DroppedTrafficCard";

type SiteDropHealth = components["schemas"]["SiteDropHealth"];

afterEach(cleanup);

function site(reason: string): SiteDropHealth {
  return {
    site_id: 1,
    site_public_id: "pub",
    reasons: [{ reason, today: 4, previous_7_days: 0, trailing_7_day_average: 0, spike: false }],
    top_bot_rules: [],
  } as unknown as SiteDropHealth;
}

it("labels too_old drops", () => {
  render(<DroppedTrafficCard site={site("too_old")} />);
  expect(screen.getByText("Too old")).toBeInTheDocument();
});

it("falls back to the raw name for an unknown reason", () => {
  render(<DroppedTrafficCard site={site("brand_new_reason")} />);
  expect(screen.getByText("brand_new_reason")).toBeInTheDocument();
});

it("labels the app report drops", () => {
  render(<DroppedTrafficCard site={site("app_invalid")} />);
  expect(screen.getByText("App report invalid")).toBeInTheDocument();
});

it("labels and explains every reason the API can return", () => {
  const spec = readFileSync("../internal/api/openapi.yaml", "utf8");
  const reasons = /enum: \[(bot_user_agent[^\]]*)\]/.exec(spec)?.[1].split(", ") ?? [];
  expect(reasons).toContain("app_spans_rate_limited");
  expect(reasons).toContain("app_not_stored");
  expect(Object.keys(pagesReportHealth.reasons).sort()).toEqual([...reasons].sort());
  expect(Object.keys(pagesReportHealth.explanations).sort()).toEqual([...reasons].sort());
});
