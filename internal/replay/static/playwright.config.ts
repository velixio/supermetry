import { defineConfig } from "@playwright/test";

const server = `http://127.0.0.1:${process.env.REPLAY_TEST_PORT ?? 4177}`;

export default defineConfig({
  testDir: "./e2e",
  // A test.only that was left in a file would leave out all the others.
  forbidOnly: !!process.env.CI,
  fullyParallel: false,
  workers: 1,
  timeout: 30_000,
  use: {
    baseURL: server,
    browserName: "chromium",
    headless: true,
    trace: "retain-on-failure",
    launchOptions: process.env.CHROME ? { executablePath: process.env.CHROME } : {},
  },
  webServer: {
    command: "bun run e2e/server.ts",
    url: `${server}/health`,
    reuseExistingServer: false,
  },
});
