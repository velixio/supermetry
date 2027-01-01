import "@testing-library/jest-dom/vitest";

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";

import { HealthPage } from "./HealthPage";
import { privateRequest } from "@/features/settings/privateApi";

vi.mock("@/features/settings/privateApi", () => ({
  privateRequest: vi.fn(),
}));

const request = vi.mocked(privateRequest);

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

it.each([
  [undefined, "Supermetry dev"],
  ["1.4.2", "Supermetry 1.4.2"],
])("shows build version %s in the header", async (version, label) => {
  request.mockResolvedValue({
    ingest_rate: 0,
    drops_503: 0,
    bots_filtered: 0,
    queue_depth: 0,
    close_lag_seconds: 0,
    duplicates: 0,
    late_drops: 0,
    clock_skew_clamps: 0,
    failed_profile_erasures: 0,
    failed_app_user_erasures: 0,
    instance_scope: true,
    rollup_backfill: { status: "finished", days_done: 0, total_days: 0 },
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  render(
    <QueryClientProvider client={client}>
      <HealthPage version={version} />
    </QueryClientProvider>,
  );

  expect(await screen.findByText(label)).toBeVisible();
});

it("shows historical breakdown backfill progress", async () => {
  request.mockResolvedValue({
    ingest_rate: 0,
    drops_503: 0,
    bots_filtered: 0,
    queue_depth: 0,
    close_lag_seconds: 0,
    duplicates: 0,
    late_drops: 0,
    clock_skew_clamps: 0,
    instance_scope: true,
    rollup_backfill: { status: "running", days_done: 37, total_days: 120 },
  });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });

  render(
    <QueryClientProvider client={client}>
      <HealthPage />
    </QueryClientProvider>,
  );

  expect(
    await screen.findByText("Updating historical breakdowns: 37 of 120 days"),
  ).toBeVisible();
});

it("hides historical breakdown progress after completion", async () => {
  request.mockResolvedValue({
    ingest_rate: 0,
    drops_503: 0,
    bots_filtered: 0,
    queue_depth: 0,
    close_lag_seconds: 0,
    duplicates: 0,
    late_drops: 0,
    clock_skew_clamps: 0,
    instance_scope: true,
    rollup_backfill: { status: "finished", days_done: 120, total_days: 120 },
  });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });

  render(
    <QueryClientProvider client={client}>
      <HealthPage />
    </QueryClientProvider>,
  );

  expect(await screen.findByText("Data health")).toBeVisible();
  expect(
    screen.queryByText(/Updating historical breakdowns/),
  ).not.toBeInTheDocument();
});

it("shows collection reliability signals in a distinct section", async () => {
  request.mockResolvedValue({
    ingest_rate: 17,
    drops_503: 2,
    bots_filtered: 11,
    queue_depth: 4,
    close_lag_seconds: 9,
    duplicates: 23,
    late_drops: 5,
    clock_skew_clamps: 7,
    failed_profile_erasures: 0,
    failed_app_user_erasures: 0,
    instance_scope: true,
    rollup_backfill: { status: "finished", days_done: 120, total_days: 120 },
  });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });

  render(
    <QueryClientProvider client={client}>
      <HealthPage />
    </QueryClientProvider>,
  );

  const collection = await screen.findByRole("region", { name: "Collection" });
  await screen.findByText("23");
  expect(collection).toHaveTextContent("Duplicates23");
  expect(collection).toHaveTextContent("Late drops5");
  expect(collection).toHaveTextContent("Clock-skew clamps7");
  expect(collection).not.toHaveTextContent("Events rejected");
});

it("shows failed profile erasure requests that need attention", async () => {
  request.mockResolvedValue({
    ingest_rate: 0,
    drops_503: 0,
    bots_filtered: 0,
    queue_depth: 0,
    close_lag_seconds: 0,
    duplicates: 0,
    late_drops: 0,
    clock_skew_clamps: 0,
    failed_profile_erasures: 2,
    failed_app_user_erasures: 0,
    instance_scope: true,
    rollup_backfill: { status: "finished", days_done: 120, total_days: 120 },
  });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });

  render(
    <QueryClientProvider client={client}>
      <HealthPage />
    </QueryClientProvider>,
  );

  expect(await screen.findByRole("alert")).toHaveTextContent(
    "2 profile erasure requests need attention.",
  );
});

it.each([
  ["permission", true, "PostgreSQL refuses access because a permission is missing."],
  ["permission", true, "New statistics are not being stored"],
  ["partition", true, "Statistics for some days are not being stored"],
  ["none", true, ""],
  ["none", false, ""],
])("says why statistics are not stored: %s", async (writer_problem, instance_scope, text) => {
  request.mockResolvedValue({
    ingest_rate: 0,
    drops_503: 0,
    bots_filtered: 0,
    queue_depth: 12,
    close_lag_seconds: 0,
    duplicates: 0,
    late_drops: 0,
    clock_skew_clamps: 0,
    failed_profile_erasures: 0,
    instance_scope,
    writer_problem,
    rollup_backfill: { status: "finished", days_done: 0, total_days: 0 },
    site_drops: [],
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  render(
    <QueryClientProvider client={client}>
      <HealthPage />
    </QueryClientProvider>,
  );

  if (text) {
    expect(await screen.findByRole("alert")).toHaveTextContent(text);
  } else {
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(screen.queryByRole("alert")).toBeNull();
  }
});

it("shows failed requests to erase a user's data in app projects", async () => {
  request.mockResolvedValue({
    ingest_rate: 0,
    drops_503: 0,
    bots_filtered: 0,
    queue_depth: 0,
    close_lag_seconds: 0,
    duplicates: 0,
    late_drops: 0,
    clock_skew_clamps: 0,
    failed_profile_erasures: 0,
    failed_app_user_erasures: 1,
    instance_scope: true,
    rollup_backfill: { status: "finished", days_done: 120, total_days: 120 },
  });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });

  render(
    <QueryClientProvider client={client}>
      <HealthPage />
    </QueryClientProvider>,
  );

  expect(await screen.findByRole("alert")).toHaveTextContent(
    "1 request to erase a user's data in an app project failed.",
  );
});

it("shows per-site dropped traffic and spike warnings", async () => {
  request.mockResolvedValue({
    ingest_rate: 0,
    drops_503: 0,
    bots_filtered: 0,
    queue_depth: 0,
    close_lag_seconds: 0,
    duplicates: 0,
    late_drops: 0,
    clock_skew_clamps: 0,
    failed_profile_erasures: 0,
    failed_app_user_erasures: 0,
    instance_scope: true,
    rollup_backfill: { status: "finished", days_done: 0, total_days: 0 },
    site_drops: [
      {
        site_id: 7,
        site_public_id: "",
        reasons: [
          {
            reason: "bot_user_agent",
            today: 140,
            previous_7_days: 70,
            trailing_7_day_average: 10,
            spike: true,
          },
          {
            reason: "privacy_signal",
            today: 3,
            previous_7_days: 14,
            trailing_7_day_average: 2,
            spike: false,
          },
        ],
        top_bot_rules: [{ rule: "Googlebot\\/", count: 80 }],
      },
    ],
  });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });

  render(
    <QueryClientProvider client={client}>
      <HealthPage orgId={42} />
    </QueryClientProvider>,
  );

  const project = await screen.findByRole("button", { name: "Project 7" });
  expect(project).toHaveAttribute("aria-expanded", "false");
  fireEvent.click(project);
  expect(project).toHaveAttribute("aria-expanded", "true");
  const section = screen.getByRole("region", {
    name: "Dropped and throttled traffic",
  });
  expect(section).toHaveTextContent("Project 7");
  expect(section).toHaveTextContent("Bot user agent140");
  expect(section).toHaveTextContent("Spike");
  expect(section).toHaveTextContent("Googlebot\\/80");
  const why = screen.getByText("Why traffic is dropped", { selector: "summary" });
  expect(why).toBeVisible();
  const unused = screen.getByText(/matched an automated headless-browser signature/);
  expect(unused).not.toBeVisible();
  fireEvent.click(why);
  expect(unused).toBeVisible();
  expect(request).toHaveBeenCalledWith("GET", "/api/private/health", {
    orgId: 42,
  });
});

it("hides instance-wide counters when the server only returned site data", async () => {
  request.mockResolvedValue({
    ingest_rate: 0,
    drops_503: 0,
    bots_filtered: 0,
    queue_depth: 0,
    close_lag_seconds: 0,
    duplicates: 0,
    late_drops: 0,
    clock_skew_clamps: 0,
    failed_profile_erasures: 0,
    failed_app_user_erasures: 0,
    instance_scope: false,
    rollup_backfill: { status: "finished", days_done: 0, total_days: 0 },
    site_drops: [],
  });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });

  render(
    <QueryClientProvider client={client}>
      <HealthPage orgId={42} />
    </QueryClientProvider>,
  );

  await waitFor(() => expect(screen.queryByText("Queue depth")).toBeNull());
  expect(screen.queryByText("Events per second")).toBeNull();
  expect(
    screen.getByRole("region", { name: "Dropped and throttled traffic" }),
  ).toBeVisible();
});

it("ranks projects by today's drops and combines reasons across projects", async () => {
  request.mockResolvedValue({
    instance_scope: false,
    site_drops: [
      { site_id: 1, reasons: [], top_bot_rules: [] },
      { site_id: 2, reasons: [{ reason: "too_old", today: 6, previous_7_days: 7 }], top_bot_rules: [] },
      {
        site_id: 3,
        reasons: [
          { reason: "too_old", today: 4, previous_7_days: 7 },
          { reason: "privacy_signal", today: 8, previous_7_days: 14 },
          { reason: "clock_skew", today: 20, previous_7_days: 7 },
        ],
        top_bot_rules: [],
      },
    ],
  });
  render(
    <QueryClientProvider client={new QueryClient()}>
      <HealthPage siteNames={{ 1: "Blog", 2: "Docs", 3: "Shop" }} />
    </QueryClientProvider>,
  );

  expect(await screen.findByRole("status")).toHaveTextContent(/^18 drops today, mostly: Too old$/);
  const rows = screen.getAllByRole("row");
  expect(rows).toHaveLength(3);
  expect(within(rows[1]!).getByRole("button", { name: "Shop" })).toBeVisible();
  expect(within(rows[1]!).getAllByRole("cell").map((cell) => cell.textContent)).toEqual(["12", "3", "Privacy signal"]);
  expect(rows[2]).toHaveTextContent("Docs");
  expect(screen.getAllByText(/the browser sent DNT/).filter((p) => !p.closest("details"))).toHaveLength(1);
  expect(screen.getByText("Blog")).not.toBeVisible();
  fireEvent.click(screen.getByText("Projects with no recorded drops in this period (1)"));
  expect(screen.getByText("Blog")).toBeVisible();
});

it("reports no drops today while keeping previous drops visible", async () => {
  request.mockResolvedValue({
    instance_scope: false,
    site_drops: [
      { site_id: 2, reasons: [{ reason: "too_old", today: 0, previous_7_days: 1 }], top_bot_rules: [] },
    ],
  });
  render(
    <QueryClientProvider client={new QueryClient()}>
      <HealthPage />
    </QueryClientProvider>,
  );

  expect(await screen.findByRole("status")).toHaveTextContent(/^No drops recorded today\.$/);
  expect(screen.getByRole("cell", { name: "0.14" })).toBeVisible();
});

it("limits the summary to project counters even when the instance rejected events", async () => {
  request.mockResolvedValue({
    instance_scope: true,
    rollup_backfill: { status: "finished" },
    drops_503: 9,
    site_drops: [{ site_id: 1, reasons: [], top_bot_rules: [] }],
  });
  render(
    <QueryClientProvider client={new QueryClient()}>
      <HealthPage />
    </QueryClientProvider>,
  );

  expect(await screen.findByRole("status")).toHaveTextContent(/^No drops recorded today\.$/);
  expect(screen.getByText("Counts follow each project's local day.")).toBeVisible();
  const explanation = screen.getByText("A drop can be a whole request or part of one. Counts exclude website events rejected with HTTP 503 and logs or metrics rejected for exceeding daily quotas.");
  expect(explanation).not.toBeVisible();
  fireEvent.click(screen.getByText("Why traffic is dropped", { selector: "summary" }));
  expect(explanation).toBeVisible();
});

it("counts unreadable crash dumps in both periods", async () => {
  request.mockResolvedValue({
    instance_scope: false,
    site_drops: [{
      site_id: 1,
      reasons: [{ reason: "app_minidump_unreadable", today: 1, previous_7_days: 14 }],
      top_bot_rules: [],
    }],
  });
  render(
    <QueryClientProvider client={new QueryClient()}>
      <HealthPage />
    </QueryClientProvider>,
  );

  expect(await screen.findByRole("status")).toHaveTextContent(/^1 drop today: Crash dump unreadable$/);
  expect(screen.getAllByRole("cell").map((cell) => cell.textContent)).toEqual(["1", "2", "Crash dump unreadable"]);
});

it("attaches the spike to its reason even when another reason leads", async () => {
  request.mockResolvedValue({
    instance_scope: false,
    site_drops: [{
      site_id: 1,
      reasons: [
        { reason: "bot_user_agent", today: 500, previous_7_days: 3500, spike: false },
        { reason: "privacy_signal", today: 100, previous_7_days: 7, spike: true },
      ],
      top_bot_rules: [],
    }],
  });
  render(
    <QueryClientProvider client={new QueryClient()}>
      <HealthPage />
    </QueryClientProvider>,
  );

  const row = await screen.findByRole("row", { name: /Bot user agent/ });
  expect(within(row).getByText("Spike").parentElement).toHaveTextContent(/^Privacy signal\s*Spike$/);
});
