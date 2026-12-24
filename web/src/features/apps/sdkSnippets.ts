import { dataApps } from '@/messages/dataApps'

/** Per-SDK setup for unmodified Sentry SDKs: only the DSN and the release are set. */
export const releaseSentence = (): string => dataApps.sdk.releaseSentence

export type SdkSnippet = { value: string; label: string; note: string; code: string }

/** The DSN placeholder shown before a key exists. */
export const dsnPlaceholder = 'https://<public key>@<host>/<project id>'

export function sdkSnippets(dsn: string): SdkSnippet[] {
  const { labels, notes } = dataApps.sdk
  return [
    {
      value: 'browser', label: labels.browser, note: 'npm install @sentry/browser',
      code: `import * as Sentry from "@sentry/browser";

Sentry.init({
  dsn: "${dsn}",
  release: "my-app@1.0.0", // your app's version
});`,
    },
    {
      value: 'react', label: 'React', note: 'npm install @sentry/react',
      code: `import * as Sentry from "@sentry/react";

Sentry.init({
  dsn: "${dsn}",
  release: "my-app@1.0.0", // your app's version
});

Sentry.captureException(new Error("Test error")); // sends a test error; remove it afterwards`,
    },
    {
      value: 'node', label: 'Node', note: 'npm install @sentry/node',
      code: `const Sentry = require("@sentry/node");

Sentry.init({
  dsn: "${dsn}",
  release: "my-app@1.0.0", // your app's version
});`,
    },
    {
      value: 'electron', label: 'Electron', note: notes.electron,
      code: `const Sentry = require("@sentry/electron/main");

Sentry.init({
  dsn: "${dsn}",
  release: "my-app@1.0.0", // your app's version
});`,
    },
    {
      value: 'python', label: 'Python', note: 'pip install sentry-sdk',
      code: `import sentry_sdk

sentry_sdk.init(
    dsn="${dsn}",
    release="my-app@1.0.0",  # your app's version
)`,
    },
    {
      value: 'go', label: 'Go', note: 'go get github.com/getsentry/sentry-go',
      code: `err := sentry.Init(sentry.ClientOptions{
    Dsn:     "${dsn}",
    Release: "my-app@1.0.0", // your app's version
})`,
    },
    {
      value: 'php', label: 'PHP', note: 'composer require sentry/sentry',
      code: `<?php

require_once __DIR__ . '/vendor/autoload.php';

\\Sentry\\init([
    'dsn' => '${dsn}',
    'release' => 'my-app@1.0.0', // your app's version
]);

\\Sentry\\captureException(new \\Exception('Test error')); // sends a test error; remove it afterwards`,
    },
    {
      value: 'java', label: 'Java', note: notes.java,
      code: `import io.sentry.Sentry;

Sentry.init(options -> {
  options.setDsn("${dsn}");
  options.setRelease("my-app@1.0.0"); // your app's version
});

Sentry.captureException(new Exception("Test error")); // sends a test error; remove it afterwards`,
    },
    {
      value: 'dotnet', label: '.NET', note: 'dotnet add package Sentry',
      code: `using System;
using Sentry;

SentrySdk.Init(options =>
{
    options.Dsn = "${dsn}";
    options.Release = "my-app@1.0.0"; // your app's version
});

SentrySdk.CaptureException(new Exception("Test error")); // sends a test error; remove it afterwards`,
    },
    {
      value: 'ruby', label: 'Ruby', note: 'bundle add sentry-ruby',
      code: `require 'sentry-ruby'

Sentry.init do |config|
  config.dsn = '${dsn}'
  config.release = 'my-app@1.0.0' # your app's version
end

# sends a test error; remove it afterwards
begin
  raise 'Test error'
rescue => error
  Sentry.capture_exception(error)
end`,
    },
    {
      value: 'android', label: 'Android', note: notes.android,
      code: `SentryAndroid.init(this) { options ->
    options.dsn = "${dsn}"
    options.release = "my-app@1.0.0" // your app's version
}`,
    },
    {
      value: 'cocoa', label: labels.cocoa, note: notes.cocoa,
      code: `SentrySDK.start { options in
    options.dsn = "${dsn}"
    options.releaseName = "my-app@1.0.0" // your app's version
}`,
    },
  ]
}

/** Sending user feedback with the Sentry JavaScript SDK (checked against 11.29: `feedbackIntegration` loads nothing from elsewhere). */
export const feedbackSnippets = {
  widget: `Sentry.init({
  // dsn and release as before
  integrations: [
    // names and email addresses are not stored
    Sentry.feedbackIntegration({ showName: false, showEmail: false }),
  ],
});`,
  own: `const eventId = Sentry.captureException(error); // optional
Sentry.captureFeedback({
  message: "The export button does nothing",
  associatedEventId: eventId,
  url: location.href, // browser only
});`,
  unsupportedDialog: 'showReportDialog', // loads its form from the server, which Supermetry does not serve
} as const

/** The OTLP/HTTP traces endpoint of a project: exporters append `/v1/traces` themselves. */
export function otlpEndpoint(origin: string, siteId: number): string {
  return `${origin}/api/${siteId}/otlp`
}

/** Environment variables for any OpenTelemetry SDK exporting over OTLP/HTTP. */
export function otelEnvSnippet(endpoint: string, key: string): string {
  return `OTEL_EXPORTER_OTLP_ENDPOINT=${endpoint}
OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
OTEL_EXPORTER_OTLP_HEADERS=authorization=Bearer ${key}`
}

/** Sending logs with a Sentry SDK. No switch: JavaScript 11 removed `enableLogs`, and only versions before 10.71.0 need it (Python: before 2.68.0). */
export const sentryLogsSnippet = `// JavaScript
Sentry.logger.info("Order created", { plan: "pro" });

# Python
sentry_sdk.logger.info("Order created", attributes={"plan": "pro"})`

/** Turning on transactions in Sentry SDKs that already have the DSN; 1.0 sends every transaction, so lower it for busy apps. */
export function tracingSnippets(): { value: string; label: string; code: string }[] {
  const { labels } = dataApps.sdk
  return [
    { value: 'browser', label: labels.browser, code: 'Sentry.init({\n  // dsn and release as above\n  integrations: [Sentry.browserTracingIntegration()],\n  tracesSampleRate: 1.0,\n});' },
    { value: 'node', label: 'Node.js', code: 'Sentry.init({\n  // dsn and release as above\n  tracesSampleRate: 1.0,\n});' },
    { value: 'python', label: 'Python', code: 'sentry_sdk.init(\n    # dsn and release as above\n    traces_sample_rate=1.0,\n)' },
    { value: 'go', label: 'Go', code: 'sentry.Init(sentry.ClientOptions{\n    // Dsn and Release as above\n    EnableTracing:    true,\n    TracesSampleRate: 1.0,\n})' },
    { value: 'android', label: 'Android', code: 'options.tracesSampleRate = 1.0' },
    { value: 'cocoa', label: labels.cocoa, code: 'options.tracesSampleRate = 1.0' },
  ]
}
