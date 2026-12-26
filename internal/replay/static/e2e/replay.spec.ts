import { expect, test, type Page, type Request } from "@playwright/test";

type State = {
  uploads: Array<{ text: string; trigger: string | null; page: string | null; sequence: string | null; version: string | null }>;
  starts: number;
  started: Array<{ u?: string; c?: boolean }>;
  cssPuts: Array<{ hash: string; text: string }>;
  refused: Array<{ status: number; at: number }>;
};

async function reset(page: Page) {
  await page.request.post("/test/reset");
}

async function state(page: Page): Promise<State> {
  return await (await page.request.get("/test/state")).json();
}

async function flush(page: Page, parts = 1) {
  await page.evaluate(() => dispatchEvent(new Event("pagehide")));
  await expect.poll(async () => (await state(page)).uploads.length).toBeGreaterThanOrEqual(parts);
}

// Opens the page and waits until the recorder runs: what happens before is not recorded.
async function open(page: Page, path: string) {
  await page.goto(path);
  await expect.poll(() => page.evaluate(() => typeof (window as typeof window & { supermetry?: { _replayStop?: unknown } }).supermetry?._replayStop)).toBe("function");
}

// What the pages have asked and is not answered yet.
const asked = new Set<Request>();

// Moves the clock of the page, and then waits for the answers: otherwise the clock runs ahead of
// a server that needs a moment, and the times in a test mean nothing.
async function advance(page: Page, milliseconds: number) {
  await page.clock.runFor(milliseconds);
  await page.waitForTimeout(20);
  await expect.poll(() => asked.size, { intervals: [5, 10, 20] }).toBe(0);
}

// Moves the clock until the server has seen what the test expects.
async function until(page: Page, seen: (state: State) => boolean) {
  await expect(async () => {
    await advance(page, 5_000);
    expect(seen(await state(page))).toBe(true);
  }).toPass({ timeout: 20_000, intervals: [1] });
}

test.beforeEach(async ({ page, context }) => {
  asked.clear();
  context.on("request", (request) => { if (new URL(request.url()).pathname.startsWith("/api/")) asked.add(request); });
  context.on("requestfinished", (request) => { asked.delete(request); });
  context.on("requestfailed", (request) => { asked.delete(request); });
  await page.addInitScript(() => Object.defineProperty(navigator, "webdriver", { get: () => false }));
  await reset(page);
});

test("always masks password and card inputs when site masking is off", async ({ page }) => {
  await open(page, "/full");
  await page.locator("#password").fill("secret-password-927");
  await page.locator("#card").fill("4111111111111111");
  await page.locator("body").click();
  await flush(page);

  const payload = (await state(page)).uploads.map((upload) => upload.text).join("\n");
  expect(payload).not.toContain("secret-password-927");
  expect(payload).not.toContain("4111111111111111");
});

test("records ordinary text when site masking is off", async ({ page }) => {
  await open(page, "/full");
  await page.locator("#ordinary").fill("ordinary-visible-text-314");
  await page.locator("body").click();
  await flush(page);

  const payload = (await state(page)).uploads.map((upload) => upload.text).join("\n");
  expect(payload).toContain("ordinary-visible-text-314");
});

test("uploads the trigger buffer after an uncaught error", async ({ page }) => {
  await open(page, "/trigger");
  await page.evaluate(() => setTimeout(() => { throw new Error("trigger replay"); }, 0));

  await expect.poll(async () => (await state(page)).uploads.some((upload) => upload.trigger === "error")).toBe(true);
});

test("does not call start when saveData is enabled", async ({ page }) => {
  await page.addInitScript(() => {
    Object.defineProperty(navigator, "connection", {
      configurable: true,
      value: { saveData: true, effectiveType: "4g" },
    });
  });
  await page.goto("/save-data");
  await page.waitForTimeout(250);

  expect((await state(page)).starts).toBe(0);
});

test("always consent waits for an explicit grant", async ({ page }) => {
  await page.goto("/consent-always");
  expect((await state(page)).starts).toBe(0);

  await page.evaluate(() => (window as typeof window & { supermetry?: { consent?(granted: boolean): void } }).supermetry?.consent?.(true));
  await expect.poll(async () => (await state(page)).starts).toBe(1);
});

test("manual trigger stays disabled even with a custom reason", async ({ page }) => {
  await open(page, "/trigger/manual-off");
  await expect.poll(async () => (await state(page)).starts).toBe(1);

  await page.evaluate(() => (window as typeof window & { supermetry?: { replay?: { trigger(reason?: string): void } } }).supermetry?.replay?.trigger("custom"));
  await page.waitForTimeout(250);
  expect((await state(page)).uploads).toHaveLength(0);
});

test("URL trigger reacts to SPA navigation", async ({ page }) => {
  await open(page, "/trigger/url-spa");
  await expect.poll(async () => (await state(page)).starts).toBe(1);

  await page.evaluate(() => history.pushState({}, "", "/checkout"));
  await expect.poll(async () => (await state(page)).uploads.some((upload) => upload.trigger === "url")).toBe(true);
});

test("SPA navigation starts a new replay page chunk", async ({ page }) => {
  await open(page, "/full");
  await expect.poll(async () => (await state(page)).starts).toBe(1);
  await page.locator("#ordinary").fill("first page");
  await page.evaluate(() => history.pushState({}, "", "/next-page"));
  await page.locator("#ordinary").fill("second page");
  await flush(page, 2);

  const uploads = (await state(page)).uploads;
  expect(uploads.length).toBeGreaterThanOrEqual(2);
  expect(uploads[0].page).toBe("1");
  expect(uploads[1].page).toBe("1");
});

test("trigger ring keeps the preceding minute across a checkpoint", async ({ page }) => {
  await page.clock.install();
  await open(page, "/trigger");
  await expect.poll(async () => (await state(page)).starts).toBe(1);
  await page.locator("#ordinary").fill("before-wrap-history");
  await page.locator("body").click();

  await page.clock.fastForward(61_000);
  await page.locator("#ordinary").fill("after-wrap-event");
  await page.locator("body").click();
  await page.evaluate(() => (window as typeof window & { supermetry?: { replay?: { trigger(): void } } }).supermetry?.replay?.trigger());
  await expect.poll(async () => (await state(page)).uploads.length).toBeGreaterThan(0);

  const payload = (await state(page)).uploads.map((upload) => upload.text).join("\n");
  expect(payload).toContain("before-wrap-history");
  expect(payload).toContain("after-wrap-event");
  const events = payload.trim().split("\n").map((line) => JSON.parse(line) as { type: number });
  expect(events.filter((event) => event.type === 2).length).toBeGreaterThanOrEqual(2);
});

test("hidden visibility preflushes before pagehide", async ({ page }) => {
  await open(page, "/full");
  await expect.poll(async () => (await state(page)).starts).toBe(1);
  await page.locator("#ordinary").fill("visibility-preflush");
  await page.locator("body").click();

  await page.evaluate(() => {
    Object.defineProperty(document, "hidden", { configurable: true, value: true });
    document.dispatchEvent(new Event("visibilitychange"));
  });
  await expect.poll(async () => (await state(page)).uploads.some((upload) => upload.text.includes("visibility-preflush"))).toBe(true);
});

test("runtime opt-out stops replay without uploading buffered input", async ({ page }) => {
  await open(page, "/full");
  await expect.poll(async () => (await state(page)).starts).toBe(1);
  await page.locator("#ordinary").fill("discard-after-opt-out");
  await page.locator("body").click();

  await page.evaluate(() => (window as typeof window & { supermetry?: { optOut(): void } }).supermetry?.optOut());
  await page.evaluate(() => dispatchEvent(new Event("pagehide")));
  await page.waitForTimeout(250);
  expect((await state(page)).uploads).toHaveLength(0);
});

test("consent withdrawal stops an active replay", async ({ page }) => {
  await page.goto("/consent-always");
  await page.evaluate(() => (window as typeof window & { supermetry?: { consent(granted: boolean): void } }).supermetry?.consent(true));
  await expect.poll(async () => (await state(page)).starts).toBe(1);
  await expect.poll(() => page.evaluate(() => typeof (window as typeof window & { supermetry?: { _replayStop?: unknown } }).supermetry?._replayStop)).toBe("function");
  await page.locator("#ordinary").fill("discard-after-withdrawal");
  await page.locator("body").click();

  await page.evaluate(() => (window as typeof window & { supermetry?: { consent(granted: boolean): void } }).supermetry?.consent(false));
  await page.evaluate(() => dispatchEvent(new Event("pagehide")));
  await page.waitForTimeout(250);
  expect((await state(page)).uploads).toHaveLength(0);
});

test("idle timeout flushes the pending tail before stopping", async ({ page }) => {
  await page.clock.install();
  await open(page, "/full");
  await expect.poll(async () => (await state(page)).starts).toBe(1);
  await expect.poll(() => page.evaluate(() => typeof (window as typeof window & { supermetry?: { _replayStop?: unknown } }).supermetry?._replayStop)).toBe("function");
  await page.locator("#ordinary").fill("idle-tail-event");
  await page.locator("body").click();

  await page.clock.fastForward(121_000);
  await expect.poll(async () => (await state(page)).uploads.some((upload) => upload.text.includes("idle-tail-event"))).toBe(true);
});

test("pagehide stops an untriggered ring without uploading it later", async ({ page }) => {
  await open(page, "/trigger");
  await expect.poll(async () => (await state(page)).starts).toBe(1);
  await page.evaluate(() => dispatchEvent(new Event("pagehide")));
  await page.evaluate(() => (window as typeof window & { supermetry?: { replay?: { trigger(): void } } }).supermetry?.replay?.trigger());
  await page.waitForTimeout(250);
  expect((await state(page)).uploads).toHaveLength(0);
});

test("oversized trigger snapshot fails closed without recorder errors", async ({ page }) => {
  const errors: Error[] = [];
  page.on("pageerror", (error) => errors.push(error));
  await page.goto("/trigger/huge");
  await expect.poll(async () => (await state(page)).starts).toBe(1);
  await page.waitForTimeout(250);
  await page.evaluate(() => (window as typeof window & { supermetry?: { replay?: { trigger(): void } } }).supermetry?.replay?.trigger());
  await page.waitForTimeout(250);
  await page.evaluate(() => history.pushState({}, "", "/after-oversized-stop"));
  await page.waitForTimeout(50);

  expect(errors).toHaveLength(0);
  expect((await state(page)).uploads).toHaveLength(0);
});

test("consent re-grant starts a fresh replay", async ({ page }) => {
  await page.goto("/consent-always");
  await page.evaluate(() => (window as typeof window & { supermetry?: { consent(granted: boolean): void } }).supermetry?.consent(true));
  await expect.poll(async () => (await state(page)).starts).toBe(1);
  await expect.poll(() => page.evaluate(() =>
    typeof (window as typeof window & { supermetry?: { _replayStop?: unknown } }).supermetry?._replayStop,
  )).toBe("function");
  await page.evaluate(() => (window as typeof window & { supermetry?: { consent(granted: boolean): void } }).supermetry?.consent(false));
  await expect.poll(() => page.evaluate(() =>
    Boolean((window as typeof window & { supermetry?: { _replay?: unknown } }).supermetry?._replay),
  )).toBe(false);
  await page.evaluate(() => (window as typeof window & { supermetry?: { consent(granted: boolean): void } }).supermetry?.consent(true));

  await expect.poll(async () => (await state(page)).starts).toBe(2);
});

test("opt-in starts a fresh replay after runtime opt-out", async ({ page }) => {
  await open(page, "/full");
  await expect.poll(async () => (await state(page)).starts).toBe(1);
  await expect.poll(() => page.evaluate(() =>
    typeof (window as typeof window & { supermetry?: { _replayStop?: unknown } }).supermetry?._replayStop,
  )).toBe("function");
  await page.evaluate(() => (window as typeof window & { supermetry?: { optOut(): void; optIn(): void } }).supermetry?.optOut());
  await expect.poll(() => page.evaluate(() =>
    Boolean((window as typeof window & { supermetry?: { _replay?: unknown } }).supermetry?._replay),
  )).toBe(false);
  await page.evaluate(() => (window as typeof window & { supermetry?: { optOut(): void; optIn(): void } }).supermetry?.optIn());

  await expect.poll(async () => (await state(page)).starts).toBe(2);
});

test("uploads a large stylesheet once before snapshots reference it", async ({ page }) => {
  await open(page, "/full/css");
  await expect.poll(async () => (await state(page)).cssPuts.length).toBe(1);
  await page.evaluate(() => history.pushState({}, "", "/full/css/next"));
  await page.evaluate(() => dispatchEvent(new Event("pagehide")));
  await expect.poll(async () => (await state(page)).uploads
    .flatMap((upload) => upload.text.trim().split("\n"))
    .filter(Boolean)
    .map((line) => JSON.parse(line) as { type: number })
    .filter((event) => event.type === 2).length).toBeGreaterThanOrEqual(2);

  const recorded = await state(page);
  expect(recorded.cssPuts).toHaveLength(1);
  expect(recorded.cssPuts[0].text.length).toBeGreaterThan(200_000);
  const snapshots = recorded.uploads
    .flatMap((upload) => upload.text.trim().split("\n"))
    .filter(Boolean)
    .map((line) => JSON.parse(line) as { type: number; data: unknown })
    .filter((event) => event.type === 2);
  expect(snapshots.length).toBeGreaterThanOrEqual(2);
  const secondSnapshot = JSON.stringify(snapshots[1]);
  expect(secondSnapshot).toContain('"_cssRef"');
  expect(secondSnapshot).not.toContain('"_cssText"');
  expect(secondSnapshot.length).toBeLessThan(recorded.cssPuts[0].text.length / 2);
});

test("keeps stylesheet text inline when the CSS upload fails", async ({ page }) => {
  await open(page, "/full/css-fail");
  await flush(page);

  const recorded = await state(page);
  expect(recorded.cssPuts).toHaveLength(1);
  const snapshot = recorded.uploads
    .flatMap((upload) => upload.text.trim().split("\n"))
    .filter(Boolean)
    .map((line) => JSON.parse(line) as { type: number })
    .find((event) => event.type === 2);
  expect(JSON.stringify(snapshot)).toContain('"_cssText"');
  expect(JSON.stringify(snapshot)).not.toContain('"_cssRef"');
});

for (const signal of ["globalPrivacyControl", "doNotTrack"] as const) {
  test(`${signal} prevents replay even after explicit consent`, async ({ page }) => {
    await page.addInitScript((name) => Object.defineProperty(navigator, name, {
      configurable: true, get: () => name === "globalPrivacyControl" ? true : "1",
    }), signal);
    await page.goto("/full");
    await page.evaluate(() => {
      const supermetry = (window as typeof window & { supermetry?: { consent?(granted: boolean): void; optIn?(): void } }).supermetry;
      supermetry?.consent?.(true); supermetry?.optIn?.();
    });
    await page.waitForTimeout(200);
    expect((await state(page)).starts).toBe(0);
    expect((await state(page)).uploads).toHaveLength(0);
  });
}

// Lets time pass until the server has seen this many parts, stored or not.
async function pass(page: Page, parts: number) {
  await until(page, ({ uploads, refused }) => uploads.length + refused.length >= parts);
}

const types = (text: string) => text.trim().split("\n").map((line) => (JSON.parse(line) as { type: number }).type);

for (const { name, answers, page: startsPage } of [
  { name: "a refused part", answers: [400], page: "1" },
  { name: "a server that is away and does not know the recording afterwards", answers: [503, 502, 400], page: "1" },
  { name: "a server that is away for a while", answers: [503, 503], page: "0" },
]) {
  test(`goes on with a new snapshot after ${name}`, async ({ page }) => {
    await page.clock.install();
    await page.goto("/full/masked");
    await page.clock.runFor(1_000);
    await pass(page, 1);
    expect((await state(page)).uploads[0].page).toBe("1");

    await page.request.post("/test/answers", { data: answers });
    await page.evaluate(() => { document.querySelector("#ready")!.textContent = "secret-while-away-551"; });
    await pass(page, 2 + answers.length);
    const { uploads, refused } = await state(page);
    expect(refused.map((part) => part.status)).toEqual(answers);
    // The next stored part starts with the page itself, masked like the first one.
    expect(uploads[1].page).toBe(startsPage);
    expect(types(uploads[1].text).slice(0, 2)).toEqual([4, 2]);
    expect(uploads[1].text).not.toContain("secret-while-away-551");
    expect(uploads[1].text).toContain("******");

    await page.evaluate(() => { document.querySelector("#ready")!.textContent = "x"; });
    await pass(page, 3 + answers.length);
    expect((await state(page)).uploads[2].page).toBe("0");
  });
}

test("a first part that is lost is sent as the start of the page again", async ({ page }) => {
  await page.request.post("/test/answers", { data: [503] });
  await page.clock.install();
  await page.goto("/full");
  await page.clock.runFor(1_000);
  await pass(page, 2);
  const { uploads } = await state(page);
  expect(uploads[0].page).toBe("1");
  expect(types(uploads[0].text).slice(0, 2)).toEqual([4, 2]);
});

test("stops when the server keeps refusing", async ({ page }) => {
  await page.request.post("/test/answers", { data: Array(20).fill(400) });
  await page.clock.install();
  await page.goto("/full");
  await page.clock.runFor(1_000);
  await pass(page, 4);
  await page.locator("#ordinary").fill("more");
  await wait(page, 60);
  expect((await state(page)).refused.length).toBe(4);
});

// Lets time pass in steps, so that what a page asks for can arrive.
async function wait(page: Page, seconds: number) {
  for (let i = 0; i < seconds; i += 5) await advance(page, 5_000);
}

// The settings of the project change while the page is recorded: the server refuses the next
// part, and answers the next starts like this.
async function changeSettings(page: Page, next: Array<{ status?: number; m?: string; v?: string; mask?: boolean }>, answers = [403], path = "/full") {
  await page.clock.install();
  await open(page, path);
  await page.clock.runFor(1_000);
  await pass(page, 1);
  await page.request.post("/test/settings", { data: next });
  await page.request.post("/test/answers", { data: answers });
  await page.locator("#ordinary").fill("typed-under-the-old-settings");
  await pass(page, 2);
}

const show = (page: Page, text: string) => page.evaluate((value) => { document.querySelector("#ready")!.textContent = value; }, text);
const consent = (page: Page, granted: boolean) => page.evaluate((value) => (window.supermetry as unknown as { consent(granted: boolean): void }).consent(value), granted);

async function hide(page: Page, hidden: boolean) {
  await page.evaluate((value) => {
    Object.defineProperty(document, "hidden", { configurable: true, get: () => value });
    document.dispatchEvent(new Event("visibilitychange"));
  }, hidden);
}

test("begins a new recording with the new settings", async ({ page }) => {
  await changeSettings(page, [{ v: "new-policy", mask: true }]);
  await show(page, "shown-while-nothing-is-recorded");
  await wait(page, 25);
  expect((await state(page)).starts).toBe(1);
  await show(page, "shown-before-the-new-recording");
  await pass(page, 3);
  await show(page, "shown-in-the-new-recording");
  await pass(page, 4);

  const { uploads, refused, starts } = await state(page);
  expect([refused.length, starts]).toEqual([1, 2]);
  const [first, ...later] = uploads;
  expect(first.version).toBe("test-policy");
  expect(later.length).toBeGreaterThan(1);
  expect(later.map((part) => part.version)).toEqual(later.map(() => "new-policy"));
  expect([later[0].page, later[0].sequence]).toEqual(["1", "0"]);
  expect(later.slice(1).every((part) => part.page === "0")).toBe(true);
  expect(types(later[0].text).slice(0, 2)).toEqual([4, 2]);
  const text = later.map((part) => part.text).join("");
  expect(text).not.toMatch(/typed-under|shown-/);
  expect(text).toContain("*".repeat("shown-in-the-new-recording".length));
  // One snapshot: only one recorder is running.
  expect(types(text).filter((type) => type === 2)).toHaveLength(1);
});

const clear = (uploads: State["uploads"]) => uploads.map((part) => part.text).join("");

test("does not record without masking what was typed under masking", async ({ page }) => {
  await changeSettings(page, [{ v: "new-policy", mask: false }], [403], "/full/masked");
  await until(page, ({ starts }) => starts === 2);
  await show(page, "shown-after-the-change");
  await wait(page, 200);

  // The page load stays quiet, whatever the visitor chooses.
  await consent(page, true);
  await consent(page, false);
  await consent(page, true);
  await page.evaluate(() => { const api = window.supermetry as unknown as { optOut(): void; optIn(): void }; api.optOut(); api.optIn(); });
  await page.evaluate(() => history.pushState({}, "", "/full/masked"));
  await wait(page, 200);
  const { uploads, starts } = await state(page);
  expect([uploads.length, starts]).toEqual([1, 2]);
  expect(clear(uploads)).not.toMatch(/typed-under|shown-after/);

  // The next one is recorded without masking.
  await page.request.post("/test/settings", { data: [{ v: "new-policy", mask: false }] });
  await open(page, "/full/masked");
  await pass(page, 3);
  const last = (await state(page)).uploads.at(-1)!;
  expect(last.version).toBe("new-policy");
  expect(last.text).toContain('"textContent":"/full/masked"');
});

test("masking that goes on, stays on and goes off again leaves the page quiet", async ({ page }) => {
  await changeSettings(page, [{ v: "second", mask: true }, { v: "third", mask: false }], [403]);
  await pass(page, 3);
  await page.request.post("/test/answers", { data: [403] });
  await page.locator("#ordinary").fill("typed-under-masking");
  await page.locator("body").click(); // a field is recorded when the visitor leaves it
  await until(page, ({ starts }) => starts === 3);
  await show(page, "shown-after-the-change");
  await wait(page, 300);
  const { uploads, starts } = await state(page);
  expect(starts).toBe(3);
  expect(uploads.some((part) => part.version === "second")).toBe(true);
  expect(uploads.some((part) => part.version === "third")).toBe(false);
  expect(clear(uploads)).not.toMatch(/typed-under|shown-after/);
});

test("a new consent does not record without masking what was typed under masking", async ({ page }) => {
  await page.clock.install();
  await open(page, "/full/masked");
  await pass(page, 1);
  await page.locator("#ordinary").fill("typed-under-masking");
  await consent(page, false);
  await page.request.post("/test/settings", { data: [{ v: "new-policy", mask: false }] });
  await consent(page, true);
  await expect.poll(async () => (await state(page)).starts).toBe(2);
  await wait(page, 100);
  const { uploads, starts } = await state(page);
  expect([uploads.length, starts]).toEqual([1, 2]);
  expect(clear(uploads)).not.toContain("typed-under");
});

test("does not record without masking what was typed while the page was masked but not recorded", async ({ page }) => {
  await changeSettings(page, [{ m: "off", v: "second", mask: true }, { v: "third", mask: false }]);
  await until(page, ({ starts }) => starts === 2);
  await page.locator("#ordinary").fill("typed-while-not-recorded");
  await page.locator("body").click();
  await consent(page, true);
  await expect.poll(async () => (await state(page)).starts).toBe(3);
  await wait(page, 100);
  const { uploads, starts } = await state(page);
  expect([uploads.length, starts]).toEqual([1, 3]);
  expect(clear(uploads)).not.toContain("typed-while-not-recorded");
});

test("a page that stays quiet loads no other recorder", async ({ page }) => {
  await changeSettings(page, [{ v: "new-policy", mask: false }], [403], "/full/masked");
  await until(page, ({ starts }) => starts === 2);
  await wait(page, 5);
  const loaded: string[] = [];
  page.on("request", (request) => loaded.push(new URL(request.url()).pathname));
  for (let i = 0; i < 3; i++) {
    await consent(page, false);
    await consent(page, true);
    await page.evaluate(() => { const api = window.supermetry as unknown as { optOut(): void; optIn(): void }; api.optOut(); api.optIn(); });
    await consent(page, true);
    await wait(page, 10);
  }
  expect(loaded.filter((path) => !path.startsWith("/test/"))).toEqual([]);
});

test("waits at least 35 seconds before it asks for the new settings", async ({ page }) => {
  // On the clock of the page: when the refused part left, and when the page asked again.
  await page.addInitScript(() => {
    Math.random = () => 0;
    const send = window.fetch;
    const times = window as unknown as { asked: number[]; sent: number[] };
    times.asked = [];
    times.sent = [];
    window.fetch = (input, init) => {
      if (String(input).includes("/start")) times.asked.push(Date.now());
      if (String(input).includes("/chunk")) times.sent.push(Date.now());
      return send(input, init);
    };
  });
  await changeSettings(page, [{ v: "new-policy" }]);
  await expect.poll(async () => (await state(page)).refused.length).toBe(1);
  const refusedAt = await page.evaluate(() => (window as unknown as { sent: number[] }).sent.at(-1)!);
  await until(page, ({ starts }) => starts === 2);
  const pause = await page.evaluate(() => (window as unknown as { asked: number[] }).asked[1]!) - refusedAt;
  expect(pause).toBeGreaterThanOrEqual(35_000);
  expect(pause).toBeLessThan(45_000);
});

test("stays quiet when the new settings do not record the visitor", async ({ page }) => {
  await changeSettings(page, [{ m: "off", v: "new-policy" }]);
  await until(page, ({ starts }) => starts === 2);
  await wait(page, 200);
  await page.evaluate(() => history.pushState({}, "", "/another"));
  await wait(page, 20);
  const { uploads, refused, starts } = await state(page);
  expect([uploads.length, refused.length, starts]).toEqual([1, 1, 2]);

  // A consent that is given later begins a recording.
  await consent(page, true);
  await expect.poll(async () => (await state(page)).starts).toBe(3);
  expect((await state(page)).started[2].c).toBe(true);
});

test("does not record while the server still has the old settings", async ({ page }) => {
  await changeSettings(page, []);
  await until(page, ({ starts }) => starts === 4);
  await wait(page, 200);
  const { uploads, refused, starts } = await state(page);
  expect([uploads.length, refused.length, starts]).toEqual([1, 1, 4]);
});

test("ends quietly when parts are refused for ever", async ({ page }) => {
  await changeSettings(page, ["a", "b", "c", "d", "e"].map((v) => ({ v })), Array(20).fill(403));
  await until(page, ({ refused }) => refused.length === 4);
  await show(page, "more");
  await wait(page, 200);
  const { uploads, refused, starts } = await state(page);
  expect([uploads.length, refused.length, starts]).toEqual([1, 4, 4]);
});

test("asks again when the server is away", async ({ page }) => {
  await changeSettings(page, [{ status: 503 }, { status: 429 }, { v: "new-policy" }]);
  await until(page, ({ uploads }) => uploads.length === 2);
  await wait(page, 100);
  const { uploads, starts } = await state(page);
  expect(starts).toBe(4);
  expect(uploads[1].version).toBe("new-policy");
});

test("does not ask again when the server refuses the page", async ({ page }) => {
  await changeSettings(page, [{ status: 400 }]);
  await until(page, ({ starts }) => starts === 2);
  await wait(page, 200);
  expect((await state(page)).starts).toBe(2);
});

test("a consent that is withdrawn ends the pause, and one that is given again starts one recorder", async ({ page }) => {
  await changeSettings(page, [{ v: "new-policy", mask: true }]);
  await wait(page, 10);
  await consent(page, false);
  await wait(page, 200);
  expect((await state(page)).starts).toBe(1);

  await consent(page, true);
  await expect.poll(async () => (await state(page)).starts).toBe(2);
  await until(page, ({ uploads }) => uploads.length === 2);
  await wait(page, 100);
  const { uploads, starts } = await state(page);
  expect(starts).toBe(2);
  expect(uploads.filter((part) => part.page === "1")).toHaveLength(2);
});

test("a consent that is withdrawn and given again while the page asks starts one recorder", async ({ page }) => {
  let release = () => {};
  const held = new Promise<void>((resolve) => { release = resolve; });
  let questions = 0;
  await changeSettings(page, [{ v: "new-policy" }, { v: "new-policy" }]);
  await page.route("**/api/replay/start*", async (route) => {
    if (++questions === 1) await held;
    await route.continue();
  });
  // The first question is not answered yet, so this does not wait for answers.
  await expect(async () => {
    await page.clock.runFor(5_000);
    expect(questions).toBe(1);
  }).toPass({ intervals: [20] });
  await consent(page, false);
  await consent(page, true);
  await expect.poll(() => questions).toBe(2);
  release();
  await expect.poll(async () => (await state(page)).starts).toBe(3);
  await pass(page, 3);
  await wait(page, 60);
  const { uploads } = await state(page);
  expect(uploads.filter((part) => part.page === "1")).toHaveLength(2);
});

test("a consent that is withdrawn before the recorder has loaded does not keep a later one from starting", async ({ page }) => {
  let release = () => {};
  const held = new Promise<void>((resolve) => { release = resolve; });
  let loads = 0;
  await page.route("**/replay.js*", async (route) => {
    if (++loads === 1) await held;
    await route.continue();
  });
  // The load event would wait for the recorder.
  await page.goto("/consent-always", { waitUntil: "commit" });
  await page.locator("#ready").waitFor();
  const loaded = page.waitForEvent("requestfinished", (request) => request.url().includes("/replay.js"));
  await consent(page, true);
  await expect.poll(() => loads).toBe(1);
  await consent(page, false);
  release();
  await loaded;
  await expect.poll(() => page.evaluate(() => (window.supermetry as { _replay?: unknown })._replay ?? null)).toBeNull();
  expect((await state(page)).starts).toBe(0);

  await consent(page, true);
  await expect.poll(async () => (await state(page)).starts).toBe(1);
  await expect.poll(() => page.evaluate(() => typeof (window.supermetry as { _replayStop?: unknown })._replayStop)).toBe("function");
  await page.locator("#ordinary").fill("typed-with-consent");
  await page.locator("body").click();
  await flush(page);
  const { starts, uploads } = await state(page);
  expect(starts).toBe(1);
  expect(uploads.map(({ text }) => text).join()).toContain("typed-with-consent");
});

for (const signal of ["globalPrivacyControl", "doNotTrack"] as const) {
  test(`${signal} during the pause ends it`, async ({ page }) => {
    await changeSettings(page, [{ v: "new-policy" }]);
    await page.evaluate((name) => Object.defineProperty(navigator, name, { configurable: true, get: () => name === "globalPrivacyControl" ? true : "1" }), signal);
    await wait(page, 300);
    expect((await state(page)).starts).toBe(1);
  });
}

test("a page in the background asks when it is visible again", async ({ page }) => {
  await changeSettings(page, [{ v: "new-policy" }]);
  await hide(page, true);
  await wait(page, 200);
  expect((await state(page)).starts).toBe(1);
  await hide(page, false);
  await expect.poll(async () => (await state(page)).starts).toBe(2);
  await hide(page, true);
  await hide(page, false);
  await wait(page, 100);
  expect((await state(page)).starts).toBe(2);
});

test("a visitor who comes back early does not shorten the pause", async ({ page }) => {
  await changeSettings(page, [{ v: "new-policy" }]);
  await hide(page, true);
  await hide(page, false);
  await wait(page, 25);
  expect((await state(page)).starts).toBe(1);
});

test("asks for the address that a single-page app shows by then", async ({ page }) => {
  await changeSettings(page, [{ v: "new-policy" }]);
  await page.evaluate(() => history.pushState({}, "", "/another"));
  await pass(page, 3);
  const { uploads, started } = await state(page);
  expect(started.map(({ u }) => new URL(u!).pathname)).toEqual(["/full", "/another"]);
  expect(uploads.filter((part) => part.page === "1")).toHaveLength(2);
});

test("leaving the page ends the pause", async ({ page }) => {
  await changeSettings(page, [{ v: "new-policy" }]);
  await page.evaluate(() => dispatchEvent(new Event("pagehide")));
  await wait(page, 200);
  expect((await state(page)).starts).toBe(1);
});

test("a recording that ended before its last part was refused does not begin again", async ({ page }) => {
  await page.clock.install();
  await open(page, "/full");
  await page.clock.runFor(1_000);
  await pass(page, 1);
  await page.request.post("/test/answers", { data: [403] });
  await page.locator("#ordinary").fill("last");
  await page.evaluate(() => dispatchEvent(new Event("pagehide")));
  await expect.poll(async () => (await state(page)).refused.length).toBe(1);
  await wait(page, 200);
  expect((await state(page)).starts).toBe(1);
});

test("each tab of a visitor waits for itself", async ({ page, context }) => {
  const other = await context.newPage();
  await other.addInitScript(() => Object.defineProperty(navigator, "webdriver", { get: () => false }));
  for (const [tab, random] of [[page, 0], [other, 0.9]] as const) await tab.addInitScript((value) => { Math.random = () => value; }, random);
  await page.clock.install(); // for all tabs
  for (const tab of [page, other]) await tab.goto("/full");
  await expect.poll(async () => (await state(page)).starts).toBe(2);
  await page.request.post("/test/answers", { data: [403, 403] });
  await page.request.post("/test/settings", { data: [{ v: "new-policy" }, { v: "new-policy" }] });
  await pass(page, 2);
  expect((await state(page)).refused).toHaveLength(2);
  await until(page, ({ starts }) => starts >= 3);
  await wait(page, 30);
  expect((await state(page)).starts).toBe(3);
  await until(page, ({ starts }) => starts >= 4);
  await wait(page, 100);
  expect((await state(page)).starts).toBe(4);
});

test("a withdrawn consent also ends a recording that waits", async ({ page }) => {
  // Counts the parts and style sheets in the page: only there is it certain which ones left before the consent was withdrawn.
  await page.addInitScript(() => {
    const send = window.fetch;
    const counted = window as unknown as { parts: number };
    counted.parts = 0;
    window.fetch = (input, init) => {
      if (/\/(chunk|css\/)/.test(String(input))) counted.parts++;
      return send(input, init);
    };
  });
  // Every try is refused: pass() can let so much time go by that the recorder tries again.
  await page.request.post("/test/answers", { data: Array(20).fill(503) });
  await page.clock.install();
  await page.goto("/full");
  await page.clock.runFor(1_000);
  await pass(page, 1);
  const before = await page.evaluate(() => {
    // Read first, so that one that the withdrawal itself sends counts as too many.
    const { parts } = window as unknown as { parts: number };
    (window.supermetry as unknown as { consent(granted: boolean): void }).consent(false);
    return parts;
  });
  expect(before).toBeGreaterThan(0);
  await wait(page, 60);
  expect(await page.evaluate(() => (window as unknown as { parts: number }).parts)).toBe(before);
  expect((await state(page)).uploads).toEqual([]);
});

type Consent = { consent(granted: boolean): void; optOut(): void };
const say = (page: Page, granted: boolean) => page.evaluate((value) => (window.supermetry as unknown as Consent).consent(value), granted);

// Everything the page asks for, apart from itself and the tracker.
function watch(page: Page) {
  const seen: string[] = [];
  page.on("request", (request) => {
    const { pathname } = new URL(request.url());
    if (!/^\/(consent-required|tracker\.js|favicon\.ico|test\/)/.test(pathname)) seen.push(pathname);
  });
  return seen;
}

for (const path of ["/consent-required", "/consent-required/always"]) {
  test(`the first consent starts one recording, and a withdrawal ends it, ${path}`, async ({ page }) => {
    await page.clock.install();
    const seen = watch(page);
    await page.goto(path);
    await page.locator("#ordinary").fill("typed-before-consent");
    await page.locator("#ready").click();
    await page.locator("#ordinary").fill("");
    await page.locator("#ready").click();
    await wait(page, 30);
    expect(seen).toEqual([]);

    await say(page, true);
    await expect.poll(() => page.evaluate(() => typeof (window.supermetry as { _replayStop?: unknown })._replayStop)).toBe("function");
    await say(page, true);
    await page.locator("#ordinary").fill("typed-with-consent");
    await page.locator("#ready").click();
    await pass(page, 1);
    await until(page, ({ uploads }) => uploads.some(({ text }) => text.includes("typed-with-consent")));
    const { starts, started, uploads } = await state(page);
    expect(starts).toBe(1);
    expect(started[0]!.c).toBe(true);
    expect(seen.filter((asked) => asked === "/replay.js")).toHaveLength(1);
    expect(uploads.map(({ text }) => text).join()).not.toContain("typed-before-consent");

    await page.locator("#ordinary").fill("typed-before-withdrawal");
    await page.locator("#ready").click();
    await say(page, false);
    await page.locator("#ordinary").fill("typed-after-withdrawal");
    await page.locator("#ready").click();
    const known = seen.length;
    await wait(page, 100);
    await page.evaluate(() => dispatchEvent(new Event("pagehide")));
    await wait(page, 5);
    expect(seen.slice(known)).toEqual([]);
    expect((await state(page)).uploads).toEqual(uploads);
  });
}

for (const [name, prepare] of Object.entries({
  "Global Privacy Control": (page: Page) => page.addInitScript(() => Object.defineProperty(navigator, "globalPrivacyControl", { get: () => true })),
  "Do Not Track": (page: Page) => page.addInitScript(() => Object.defineProperty(navigator, "doNotTrack", { get: () => "1" })),
  "a stored opt-out": (page: Page) => page.addInitScript(() => { localStorage.supermetry_ignore = "1"; }),
})) {
  test(`consent does not start a recording against ${name}`, async ({ page }) => {
    await page.clock.install();
    const seen = watch(page);
    await prepare(page);
    await page.goto("/consent-required");
    await say(page, true);
    await wait(page, 30);
    expect(seen).toEqual([]);
  });
}

test("a visitor who opts out before the consent is not recorded", async ({ page }) => {
  await page.clock.install();
  const seen = watch(page);
  await page.goto("/consent-required");
  await page.evaluate(() => (window.supermetry as unknown as Consent).optOut());
  await say(page, true);
  await wait(page, 30);
  expect(seen).toEqual([]);
});

test("after the first consent the server still decides whether to record", async ({ page }) => {
  await page.clock.install();
  await page.request.post("/test/settings", { data: [{ m: "off" }] });
  await page.goto("/consent-required");
  await say(page, true);
  await until(page, ({ starts }) => starts === 1);
  await page.locator("#ordinary").fill("typed-while-off");
  await page.locator("#ready").click();
  await wait(page, 100);
  expect(await state(page)).toMatchObject({ starts: 1, uploads: [] });
});

test("after the first consent a recording still waits for its trigger", async ({ page }) => {
  await page.clock.install();
  await page.goto("/consent-required/trigger");
  await say(page, true);
  await until(page, ({ starts }) => starts === 1);
  await wait(page, 30);
  expect((await state(page)).uploads).toEqual([]);
  await page.evaluate(() => (window.supermetry as unknown as { replay: { trigger(): void } }).replay.trigger());
  await until(page, ({ uploads }) => uploads.length > 0);
});
