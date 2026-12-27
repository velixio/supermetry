import { createRequire } from "node:module";

const require = createRequire(new URL("../../../web/package.json", import.meta.url));
const { CHROMIUM, SENTRY_DSN, SENTRY_RELEASE, SENTRY_ENVIRONMENT } = process.env;
let browser;
let step = "load Playwright from web";
try {
  const { chromium } = require("@playwright/test");
  step = "launch Chromium";
  browser = await chromium.launch({ executablePath: CHROMIUM || "/usr/bin/chromium", headless: true });
  const page = await browser.newPage();
  step = "load probe page";
  const origin = new URL(SENTRY_DSN).origin;
  await page.route(origin + "/sdk-check", (route) => route.fulfill({
    contentType: "text/html", body: '<!doctype html><script src="/probe.js"></script>',
  }));
  await page.route(origin + "/probe.js", (route) => route.fulfill({
    contentType: "application/javascript", path: process.argv[2],
  }));
  await page.goto(origin + "/sdk-check");
  step = "run SDK";
  await page.evaluate((options) => { window.result = window.probe(options); }, {
    dsn: SENTRY_DSN, release: SENTRY_RELEASE, environment: SENTRY_ENVIRONMENT,
  });
  const result = await page.waitForFunction(async () => (await window.result) || "ok", null, { timeout: 60000 });
  step = await result.jsonValue();
  if (step !== "ok") throw new Error();
} catch {
  console.error("browser failed to " + step);
  process.exitCode = 1;
} finally {
  await browser?.close();
}
