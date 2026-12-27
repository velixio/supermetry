import * as Sentry from "@sentry/node";
import { setTimeout as delay } from "node:timers/promises";

Sentry.init({
  dsn: process.env.SENTRY_DSN,
  release: process.env.SENTRY_RELEASE,
  environment: process.env.SENTRY_ENVIRONMENT,
  tracesSampleRate: 1,
  integrations: (defaults) => defaults.filter((i) => i.name !== "ContextLines"),
});
Sentry.startSession();
Sentry.setUser({ id: "probe-user", email: "probe@example.test", username: "probe-name", ip_address: "{{auto}}" });
Sentry.setTag("probe", "green");
Sentry.setContext("private_probe", { marker: "probe-hidden" });
Sentry.setExtra("marker", "probe-extra");
Sentry.addBreadcrumb({ category: "check", message: "probe crumb probe@example.test" });

function report() {
  Sentry.captureException(new Error("probe failure", { cause: new Error("probe cause") }));
}
report();
Sentry.captureMessage("probe message", "info");
await Sentry.startSpan({ name: "probe transaction", op: "task" }, () =>
  Sentry.startSpan({ name: "work", op: "probe.child" }, () => delay(20)),
);
Sentry.logger.info("probe log");
await Sentry.withMonitor(process.env.MONITOR, () => delay(20), {
  schedule: { type: "crontab", value: "0 2 * * *" },
});
Sentry.endSession();
if (!(await Sentry.close(15000))) process.exitCode = 1;
