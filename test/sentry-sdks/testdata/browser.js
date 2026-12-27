import * as Sentry from "@sentry/browser";

window.probe = async (options) => {
  let step = "initialize SDK and session";
  try {
    Sentry.init({
      ...options,
      tracesSampleRate: 1,
      integrations: [Sentry.browserTracingIntegration({
        instrumentPageLoad: false, instrumentNavigation: false,
      })],
    });
    step = "capture uncaught error";
    await new Promise((resolve) => {
      window.addEventListener("error", resolve, { once: true });
      setTimeout(() => { throw new Error("probe uncaught"); }, 0);
    });
    if (!(await Sentry.flush(15000))) return step;

    step = "capture handled error";
    Sentry.setUser({ id: "probe-user", email: "probe@example.test" });
    Sentry.setTag("probe", "green");
    Sentry.setTag("client", "browser");
    Sentry.addBreadcrumb({ category: "check", message: "probe crumb probe@example.test" });
    const associatedEventId = Sentry.captureException(
      new Error("probe failure", { cause: new Error("probe cause") }),
    );
    if (!(await Sentry.flush(15000))) return step;
    Sentry.setUser(null);
    step = "capture feedback";
    Sentry.captureFeedback({ message: "probe feedback", associatedEventId });
    step = "record transaction";
    await Sentry.startSpan({ name: "probe transaction", op: "task", forceTransaction: true }, () =>
      Sentry.startSpan({ name: "work", op: "probe.child" }, () => new Promise((r) => setTimeout(r, 20))),
    );
    step = "record log";
    Sentry.logger.info("probe log");
    step = "flush SDK";
    return (await Sentry.close(15000)) ? null : step;
  } catch {
    return step;
  }
};
