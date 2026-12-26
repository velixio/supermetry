import { expect, test, type Page } from "@playwright/test";

type State = {
  uploads: Array<{ text: string; trigger: string | null; page: string | null; sequence: string | null }>;
  starts: number;
  cssPuts: Array<{ hash: string; text: string }>;
  refused: Array<{ status: number; at: number }>;
};

async function reset(page: Page) {
  await page.request.post("/test/reset");
}

async function state(page: Page): Promise<State> {
  return await (await page.request.get("/test/state")).json();
}

async function flush(page: Page) {
  await page.evaluate(() => dispatchEvent(new Event("pagehide")));
  await expect.poll(async () => (await state(page)).uploads.length).toBeGreaterThan(0);
}

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => Object.defineProperty(navigator, "webdriver", { get: () => false }));
  await reset(page);
});

test("always masks password and card inputs when site masking is off", async ({ page }) => {
  await page.goto("/full");
  await page.locator("#password").fill("secret-password-927");
  await page.locator("#card").fill("4111111111111111");
  await page.locator("body").click();
  await flush(page);

  const payload = (await state(page)).uploads.map((upload) => upload.text).join("\n");
  expect(payload).not.toContain("secret-password-927");
  expect(payload).not.toContain("4111111111111111");
});

test("records ordinary text when site masking is off", async ({ page }) => {
  await page.goto("/full");
  await page.locator("#ordinary").fill("ordinary-visible-text-314");
  await page.locator("body").click();
  await flush(page);

  const payload = (await state(page)).uploads.map((upload) => upload.text).join("\n");
  expect(payload).toContain("ordinary-visible-text-314");
});

test("uploads the trigger buffer after an uncaught error", async ({ page }) => {
  await page.goto("/trigger");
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
  await page.goto("/trigger/manual-off");
  await expect.poll(async () => (await state(page)).starts).toBe(1);

  await page.evaluate(() => (window as typeof window & { supermetry?: { replay?: { trigger(reason?: string): void } } }).supermetry?.replay?.trigger("custom"));
  await page.waitForTimeout(250);
  expect((await state(page)).uploads).toHaveLength(0);
});

test("URL trigger reacts to SPA navigation", async ({ page }) => {
  await page.goto("/trigger/url-spa");
  await expect.poll(async () => (await state(page)).starts).toBe(1);

  await page.evaluate(() => history.pushState({}, "", "/checkout"));
  await expect.poll(async () => (await state(page)).uploads.some((upload) => upload.trigger === "url")).toBe(true);
});

test("SPA navigation starts a new replay page chunk", async ({ page }) => {
  await page.goto("/full");
  await expect.poll(async () => (await state(page)).starts).toBe(1);
  await page.locator("#ordinary").fill("first page");
  await page.evaluate(() => history.pushState({}, "", "/next-page"));
  await page.locator("#ordinary").fill("second page");
  await flush(page);

  const uploads = (await state(page)).uploads;
  expect(uploads.length).toBeGreaterThanOrEqual(2);
  expect(uploads[0].page).toBe("1");
  expect(uploads[1].page).toBe("1");
});

test("trigger ring keeps the preceding minute across a checkpoint", async ({ page }) => {
  await page.clock.install();
  await page.goto("/trigger");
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
  await page.goto("/full");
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
  await page.goto("/full");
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
  await page.goto("/full");
  await expect.poll(async () => (await state(page)).starts).toBe(1);
  await expect.poll(() => page.evaluate(() => typeof (window as typeof window & { supermetry?: { _replayStop?: unknown } }).supermetry?._replayStop)).toBe("function");
  await page.locator("#ordinary").fill("idle-tail-event");
  await page.locator("body").click();

  await page.clock.fastForward(121_000);
  await expect.poll(async () => (await state(page)).uploads.some((upload) => upload.text.includes("idle-tail-event"))).toBe(true);
});

test("pagehide stops an untriggered ring without uploading it later", async ({ page }) => {
  await page.goto("/trigger");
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
  await page.goto("/full");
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
  await page.goto("/full/css");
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
  await page.goto("/full/css-fail");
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
  await expect(async () => {
    await page.clock.runFor(5_000);
    const { uploads, refused } = await state(page);
    expect(uploads.length + refused.length).toBeGreaterThanOrEqual(parts);
  }).toPass({ timeout: 12_000, intervals: [50] });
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
  for (let i = 0; i < 6; i++) await page.clock.runFor(10_000);
  expect((await state(page)).refused.length).toBe(4);
});

test("ends at once when the settings no longer allow the recording", async ({ page }) => {
  await page.clock.install();
  await page.goto("/full");
  await page.clock.runFor(1_000);
  await pass(page, 1);
  await page.request.post("/test/answers", { data: Array(20).fill(403) });
  await page.locator("#ordinary").fill("first");
  await pass(page, 2);
  for (let i = 0; i < 6; i++) {
    await page.locator("#ordinary").fill(`more ${i}`);
    await page.clock.runFor(10_000);
  }
  await page.evaluate(() => history.pushState({}, "", "/another"));
  await page.clock.runFor(10_000);
  const { uploads, refused, starts } = await state(page);
  expect([uploads.length, refused.length, starts]).toEqual([1, 1, 1]);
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
    (window.supermetry as unknown as { _privacy(allowed: boolean): void })._privacy(false);
    return parts;
  });
  expect(before).toBeGreaterThan(0);
  for (let i = 0; i < 6; i++) await page.clock.runFor(10_000);
  expect(await page.evaluate(() => (window as unknown as { parts: number }).parts)).toBe(before);
  expect((await state(page)).uploads).toEqual([]);
});
