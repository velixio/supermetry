import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: "./e2e",
  // A test.only that was left in a file would leave out all the others.
  forbidOnly: !!process.env.CI,
  fullyParallel: false,
  workers: 1,
  timeout: 15_000,
  use: {
    baseURL: "http://127.0.0.1:4177",
    browserName: "chromium",
    headless: true,
    trace: "retain-on-failure",
    launchOptions: process.env.CHROME ? { executablePath: process.env.CHROME } : {},
  },
  webServer: {
    command: "bun run e2e/server.ts",
    url: "http://127.0.0.1:4177/health",
    reuseExistingServer: false,
  },
});
