import { defineConfig, devices } from "@playwright/test";

// Existing feature/auth fixtures deliberately exercise identified reads and replay.
// Anonymous policy is verified separately with e2e/privacy.spec.ts.
process.env.SUPERMETRY_TRACKING_MODE ??= "identified";
process.env.SUPERMETRY_REPLAY_ENABLED ??= "true";

const port = Number(process.env.SUPERMETRY_E2E_PORT);
if (!Number.isSafeInteger(port) || port < 1 || port > 65_535) {
  throw new Error("SUPERMETRY_E2E_PORT must be set to an isolated TCP port");
}
const baseURL = `http://127.0.0.1:${port}`;
const schema = `supermetry_e2e_${port}`;
const testDSN =
  process.env.SUPERMETRY_TEST_DSN ??
  "postgres://supermetry:supermetry@127.0.0.1:5432/supermetry?sslmode=disable";
const schemaDSN = new URL(testDSN);
schemaDSN.searchParams.set("options", `-csearch_path=${schema}`);
// SUPERMETRY_E2E_SSO=1 gives the server a sign-in provider, which e2e/sso.spec.ts and e2e/sso-only.spec.ts start.
// The other specs run without one.
const sso = process.env.SUPERMETRY_E2E_SSO === "1";
const ssoPort = port + 1;
process.env.SUPERMETRY_E2E_SSO_PORT = String(ssoPort);
const resetFile = `/tmp/${schema}-reset.txt`;
const sitesFile = `/tmp/${schema}-sites.json`;
const serverPIDFile = `/tmp/${schema}-server.pid`;
process.env.SUPERMETRY_TEST_DSN = testDSN;
process.env.SUPERMETRY_E2E_SCHEMA = schema;
process.env.SUPERMETRY_E2E_RESET_FILE = resetFile;
process.env.SUPERMETRY_E2E_SITES_FILE = sitesFile;
process.env.SUPERMETRY_E2E_SERVER_PID_FILE = serverPIDFile;

const serverCommand = String.raw`
set -eu
psql "$SUPERMETRY_TEST_DSN" -q -v ON_ERROR_STOP=1 -v schema="$SUPERMETRY_E2E_SCHEMA" \
  -f e2e/drop-schema.sql \
  -c "create schema \"$SUPERMETRY_E2E_SCHEMA\""
bun -e 'const fs=require("node:fs");const rows=JSON.parse(fs.readFileSync(process.argv[1],"utf8"));fs.writeFileSync(process.argv[2],JSON.stringify(rows.map(({id,host,timezone})=>({id,org_id:1,public_id:host,timezone,retention_days:0,allowed_hosts:[host],revenue_currency:"USD",revenue_currency_state:"configured"}))))' \
  ../test/golden/testdata/tiny.sites.json "$SUPERMETRY_E2E_SITES_FILE"
export SUPERMETRY_DATABASE_URL="$SUPERMETRY_E2E_DSN"
export SUPERMETRY_BASE_URL="$SUPERMETRY_E2E_BASE_URL"
export SUPERMETRY_SECRET_KEY="$SUPERMETRY_E2E_SECRET_KEY"
export SUPERMETRY_SITES_FILE="$SUPERMETRY_E2E_SITES_FILE"
../bin/supermetry migrate
../bin/supermetry load < ../test/golden/testdata/tiny.ndjson
for site in $(seq 1 100); do
  ../bin/supermetry close-days --site "$site" --from 2026-09-28 --to 2026-09-30 >/dev/null
done
# With passwords off the command refuses; the fixtures need one.
SUPERMETRY_PASSWORD_SIGNIN=true ../bin/supermetry user create --email owner@supermetry.test --org Acme > "$SUPERMETRY_E2E_RESET_FILE"
../bin/supermetry user make-admin --email owner@supermetry.test >/dev/null
export SUPERMETRY_LISTEN="127.0.0.1:$SUPERMETRY_E2E_PORT"
echo "$$" > "$SUPERMETRY_E2E_SERVER_PID_FILE"
exec ../bin/supermetry serve
`;

export default defineConfig({
  testDir: "./e2e",
  // A test.only that was left in a file would leave out all the others.
  forbidOnly: !!process.env.CI,
  fullyParallel: false,
  workers: 1,
  timeout: 30_000,
  expect: { timeout: 10_000 },
  globalSetup: "./e2e/fixtures.ts",
  outputDir: "./test-results",
  reporter: process.env.CI ? [["github"], ["html", { open: "never" }]] : "list",
  use: {
    baseURL,
    colorScheme: "light",
    reducedMotion: "reduce",
    trace: "retain-on-failure",
    screenshot: "only-on-failure",
    video: "retain-on-failure",
  },
  projects: [
    {
      name: "chromium",
      use: {
        ...devices["Desktop Chrome"],
        ...(process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH
          ? {
              launchOptions: {
                executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH,
              },
            }
          : {}),
      },
    },
    // Only the copy helper and the keyboard focus depend on the browser engine enough to run in more than one.
    { name: "firefox", testMatch: ["clipboard.spec.ts", "focus.spec.ts"], use: { ...devices["Desktop Firefox"] } },
    { name: "webkit", testMatch: "clipboard.spec.ts", use: { ...devices["Desktop Safari"] } },
  ],
  webServer: {
    command: serverCommand,
    cwd: ".",
    env: {
      SUPERMETRY_TRACKING_MODE: process.env.SUPERMETRY_TRACKING_MODE,
      SUPERMETRY_REPLAY_ENABLED: process.env.SUPERMETRY_REPLAY_ENABLED,
      SUPERMETRY_TEST_DSN: testDSN,
      SUPERMETRY_E2E_DSN: schemaDSN.toString(),
      SUPERMETRY_E2E_SCHEMA: schema,
      SUPERMETRY_E2E_BASE_URL: baseURL,
      SUPERMETRY_E2E_PORT: String(port),
      SUPERMETRY_E2E_RESET_FILE: resetFile,
      SUPERMETRY_E2E_SITES_FILE: sitesFile,
      SUPERMETRY_E2E_SERVER_PID_FILE: serverPIDFile,
      SUPERMETRY_E2E_SECRET_KEY: Buffer.alloc(32, "e").toString("base64"),
      SUPERMETRY_E2E_LOGIN_LIMIT: "100",
      ...(sso
        ? {
            SUPERMETRY_OIDC_ISSUER: `http://127.0.0.1:${ssoPort}`,
            SUPERMETRY_OIDC_CLIENT_ID: "supermetry-e2e",
            SUPERMETRY_OIDC_CLIENT_SECRET: "e2e-provider-secret",
            SUPERMETRY_OIDC_NAME: "Example ID",
            SUPERMETRY_ALLOW_PRIVATE_OIDC: "true",
            SUPERMETRY_PASSWORD_SIGNIN: process.env.SUPERMETRY_PASSWORD_SIGNIN ?? "true",
          }
        : {}),
      // Enables the Search Console provider; the Google side is mocked in the browser.
      SUPERMETRY_GSC_CLIENT_ID: "e2e-client-id.apps.googleusercontent.test",
      SUPERMETRY_GSC_CLIENT_SECRET: "e2e-client-secret",
    },
    url: `${baseURL}/readyz`,
    timeout: 300_000,
    reuseExistingServer: false,
  },
});
