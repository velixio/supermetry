# Upload source maps

Readable JavaScript stack traces need your source maps. Supermetry accepts them
from the standard Sentry upload tools; nothing but environment variables changes.

## 1. Create an upload token

In the app project's **Settings, Installation**, open **Upload source maps** and
create an upload token. It can only upload source maps and manage releases for
that project, and it already contains your server address and organization, so it
is the only secret you set. Copy it once; it is not shown again.

## 2. Inject debug IDs and upload

With `sentry-cli` (npm package `@sentry/cli`), after the build and before you publish
the files:

```sh
npm install --save-dev @sentry/cli
export SENTRY_AUTH_TOKEN="<your upload token>"
export SENTRY_PROJECT="<project id or slug>"
npx sentry-cli sourcemaps inject ./dist
npx sentry-cli sourcemaps upload --release <release> ./dist
```

**Coming from Sentry:** remove `SENTRY_ORG` (plugins: the `org` option), or set it to
your organization in Supermetry. With the old value, `sentry-cli` 4.x and plugin
version 11 ask for an organization that does not exist here. `sentry-cli` then fails
and names the right one, except for `releases list`, which only prints that there are
no releases. The Vite plugin reports a 404 in the build log, uploads nothing and still
lets the build succeed. To make the build fail instead, add
`errorHandler: (err) => { throw err; }` to the plugin options.

`SENTRY_URL` is only needed with a plain API key (scope `releases:write`) instead
of an upload token; set it to your server's address without a path.
With such a key, always name the project: if a key for the whole organization uploads
without one, the source maps are available to all projects of the organization, and a
later upload does not change that.

With Vite, `@sentry/vite-plugin` injects the debug IDs and uploads during the build. Set
`SENTRY_AUTH_TOKEN` in the environment and use the same release as your SDK:

```js
import { defineConfig } from "vite";
import { sentryVitePlugin } from "@sentry/vite-plugin";

export default defineConfig({
  build: { sourcemap: true },
  plugins: [
    sentryVitePlugin({
      url: "https://<your host>",
      authToken: process.env.SENTRY_AUTH_TOKEN,
      project: "<project id or slug>",
      release: { name: "my-app@1.0.0" },
      telemetry: false, // no usage data from the plugin to Sentry
      errorHandler: (err) => {
        throw err; // a failed upload stops the build
      },
    }),
  ],
});
```

The other Sentry bundler plugins have the same options, but only the Vite plugin was
tested.

Version 4 of `sentry-cli` is the same program as the npm package `sentry`. Its new command
names are `sentry sourcemap inject ./dist` and
`sentry sourcemap upload --release <release> ./dist`. The names above still work.

Supermetry first tries the debug IDs of images whose full URL matches the
frame. If none yields a map, it tries images with the same path, then falls
back to the release and file URL. Keep `release` in `Sentry.init` identical to the
release you upload, and at most 200 characters long (200 bytes, so fewer with accents or non-Latin letters). A map helps only events that arrive
after the upload.

## Tested versions

`make sdk-compat-sourcemaps` uploads a Vite build with each tool against a real
server and checks the upload. Tested: `@sentry/cli` 4.9.0, `@sentry/vite-plugin`
11.29.0, `sentry` (TypeScript CLI) 4.9.0. `make sdk-compat-releases` uploads source
maps and runs the release commands with `@sentry/cli` 2.58.6, 3.8.4 and 4.9.0.
