import "@testing-library/jest-dom/vitest";

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";

import { privateRequest } from "@/features/settings/privateApi";
import { OpenErasuresCard } from "./OpenErasuresCard";

vi.mock("@/features/settings/privateApi", () => ({ privateRequest: vi.fn() }));

const request = vi.mocked(privateRequest);

afterEach(() => {
  cleanup();
  vi.resetAllMocks();
});

const waiting = {
  id: 1041, status: "pending", requested_at: "2026-12-24T20:00:00Z", last_attempt_at: "2026-12-24T21:00:00Z", next_attempt_at: "2026-12-24T22:00:00Z",
  last_error: "the storage did not answer in time", left: { profile_and_visits: false, recordings: 2, linked_app: null },
};
const failed = {
  id: 1042, status: "failed", requested_at: "2026-12-24T20:00:00Z", last_attempt_at: "2026-12-24T21:00:00Z", next_attempt_at: null,
  last_error: "denied", left: { profile_and_visits: true, recordings: 1, linked_app: "not_started" },
};
const settling = {
  id: 1043, status: "settling", requested_at: "2026-12-24T20:00:00Z", last_attempt_at: "2026-12-24T21:00:00Z", next_attempt_at: "2026-12-24T21:02:00Z",
  last_error: null, left: { profile_and_visits: false, recordings: 0, linked_app: null },
};

function show() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <OpenErasuresCard orgId={3} site={{ id: 7, name: "Shop", timezone: "Asia/Kolkata" }} />
    </QueryClientProvider>,
  );
}

it("shows nothing without an open deletion", async () => {
  request.mockResolvedValue({ data: [], next_cursor: null });
  const { container } = show();
  await waitFor(() => expect(request).toHaveBeenCalledWith("GET", "/api/private/sites/7/erasures", expect.objectContaining({ orgId: 3 })));
  await new Promise((resolve) => setTimeout(resolve, 0));
  expect(container).toBeEmptyDOMElement();
});

it("says so if the list cannot be loaded", async () => {
  request.mockRejectedValue(new Error("no answer"));
  show();
  expect(await screen.findByRole("alert")).toHaveTextContent("The open profile deletions of Shop could not be loaded. no answer");
});

it("shows deletions that wait and that failed, in the time zone of the project", async () => {
  request.mockResolvedValue({ data: [waiting, failed, settling], next_cursor: null });
  show();
  const list = await screen.findByRole("list", { name: "Open profile deletions: Shop" });
  expect(screen.getAllByText("Times in Asia/Kolkata")).toHaveLength(1);
  const [first, second, third] = within(list).getAllByRole("listitem");
  expect(first).toHaveTextContent("Deletion 1041Waiting");
  expect(first).toHaveTextContent("the storage did not answer in time");
  expect(first).toHaveTextContent("Still left2 recordings");
  expect(within(first).getAllByText(/25 Dec 2026/).map((time) => time.textContent)).toEqual([
    expect.stringContaining("01:30"), expect.stringContaining("02:30"), expect.stringContaining("03:30"),
  ]);
  expect(within(first).queryByRole("button")).toBeNull();
  expect(second).toHaveTextContent("Deletion 1042Failed");
  expect(second).toHaveTextContent("Next attemptOnly after Retry");
  expect(second).toHaveTextContent("Still leftprofile and visits; 1 recording; reports in the linked app project");
  expect(third).toHaveTextContent("Deletion 1043Before the last check");
  expect(third).toHaveTextContent("Still leftthe last check");
});

it("retries a failed deletion, announces it and keeps the focus", async () => {
  let current: object = failed;
  request.mockImplementation((method) => {
    if (method === "POST") {
      current = { ...failed, status: "pending", last_error: null };
      return Promise.resolve({});
    }
    return Promise.resolve({ data: [current], next_cursor: null });
  });
  show();
  const button = await screen.findByRole("button", { name: "Retry deletion 1042" });
  button.focus();
  fireEvent.click(button);
  await waitFor(() => expect(request).toHaveBeenCalledWith("POST", "/api/private/erasures/1042/retry", { orgId: 3 }));
  expect(await screen.findByText("Deletion 1042 is queued again.")).toHaveAttribute("role", "status");
  await waitFor(() => expect(screen.queryByRole("button")).toBeNull());
  expect(screen.getByRole("listitem")).toHaveFocus();
});

it("shows why a retry was refused and leaves the button", async () => {
  request.mockImplementation((method) => (method === "POST" ? Promise.reject(new Error("only failed erasures can be retried")) : Promise.resolve({ data: [failed], next_cursor: null })));
  show();
  const button = await screen.findByRole("button", { name: "Retry deletion 1042" });
  button.focus();
  fireEvent.click(button);
  expect(await screen.findByRole("alert")).toHaveTextContent("only failed erasures can be retried");
  expect(screen.getByRole("button", { name: "Retry deletion 1042" })).toHaveFocus();
});

it("loads more", async () => {
  request.mockImplementation((_, path) => Promise.resolve(path.includes("cursor=1041") ? { data: [failed], next_cursor: null } : { data: [waiting], next_cursor: "1041" }));
  show();
  const more = await screen.findByRole("button", { name: "Load more" });
  more.focus();
  fireEvent.click(more);
  await waitFor(() => expect(screen.getAllByRole("listitem")).toHaveLength(2));
  await waitFor(() => expect(screen.getAllByRole("listitem")[1]).toHaveFocus());
  expect(screen.queryByRole("button", { name: "Load more" })).toBeNull();
});
