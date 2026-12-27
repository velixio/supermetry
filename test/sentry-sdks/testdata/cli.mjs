import { execFileSync } from "node:child_process";
import { createHash, randomUUID } from "node:crypto";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";

const { SENTRY_RELEASE: release, SENTRY_ENVIRONMENT: environment, MONITOR, VERSION } = process.env;
const cli = "/work/node_modules/.bin/sentry-cli";
const run = (program, ...args) => execFileSync(program, args, { stdio: "ignore" });
const sentry = (...args) => run(cli, ...args);
const git = (...args) => run("git", ...args);

function send(type, payload) {
  const event_id = randomUUID().replaceAll("-", "");
  const item = JSON.stringify({ release, environment, ...payload, ...(type === "event" && { event_id }) });
  const headers = JSON.stringify({ type, length: Buffer.byteLength(item) });
  writeFileSync(type, JSON.stringify({ event_id }) + "\n" + headers + "\n" + item + "\n");
  // Raw, because the parser of version 3 does not know source map images.
  if (parseInt(VERSION, 10) < 4) sentry("send-envelope", "--raw", type);
  else sentry("event", "send", "--raw", "./" + type);
}

let step = "install sentry-cli";
try {
  Object.assign(process.env, {
    SENTRY_CLI_NO_TELEMETRY: "1", DO_NOT_TRACK: "1",
    SENTRY_CLI_NO_UPDATE_CHECK: "1", SENTRY_DISABLE_UPDATE_CHECK: "1",
  });
  run("npm", "install", "--no-audit", "--no-fund", "--ignore-scripts", "@sentry/cli@" + VERSION);
  step = "prepare local commits";
  mkdirSync("repo");
  process.chdir("repo");
  git("init", "-q");
  git("config", "user.name", "SDK fixture");
  git("config", "user.email", "fixture@example.test");
  git("remote", "add", "origin", "https://example.invalid/sdk/check.git");
  for (const n of [1, 2]) {
    writeFileSync("probe.txt", release + " " + n);
    git("add", "probe.txt");
    git("commit", "-m", release + " " + n);
  }
  step = "create release";
  sentry("releases", "new", release);
  step = "set local commits";
  sentry("releases", "set-commits", release, "--local", "--ignore-missing");
  step = "finalize release";
  sentry("releases", "finalize", release);

  step = "inject source map debug ID";
  mkdirSync("dist");
  writeFileSync("dist/app.js", `function a(){b()}function b(){throw Error("probe failure")} // ${release}
//# sourceMappingURL=app.js.map
`);
  // Generated columns 13 and 30 map to lines 2 and 5 of the original.
  writeFileSync("dist/app.js.map", JSON.stringify({
    version: 3, sources: ["checkout.ts"], names: ["checkout", "validate"],
    mappings: "aACAA,iBAGAC",
    sourcesContent: ['function checkout() {\n  validate();\n}\nfunction validate() {\n  throw Error("probe failure");\n}'],
  }));
  sentry("sourcemaps", "inject", "dist");
  const map = JSON.parse(readFileSync("dist/app.js.map", "utf8"));
  const debug_id = map.debug_id || map.debugId;
  const script = readFileSync("dist/app.js", "utf8");
  if (!debug_id || !script.includes(debug_id)) throw new Error();
  const lines = script.split("\n");
  const line = lines.findIndex((text) => text.includes("function a(){b()}"));
  if (line < 0) throw new Error();
  const start = lines[line].indexOf("function a()");

  step = "upload source map";
  sentry("sourcemaps", "upload", "--wait", "--release", release, "dist");

  step = "upload ProGuard debug file";
  const hex = createHash("sha256").update(release).digest("hex").slice(0, 32);
  const uuid = hex.replace(/(.{8})(.{4})(.{4})(.{4})(.{12})/, "$1-$2-$3-$4-$5");
  writeFileSync("mapping.txt", `# compiler: R8
example.Checkout -> a.b:
    1:2:void validate():5:6 -> a
# ${release}
`);
  sentry("upload-proguard", "--uuid", uuid, "mapping.txt");

  step = "send minified event";
  // A different URL prevents a release/path lookup from masking a broken debug ID.
  const filename = "https://example.test/deployed.min.js";
  send("event", {
    platform: "javascript", level: "error", timestamp: Date.now() / 1000,
    debug_meta: { images: [{ type: "sourcemap", code_file: filename, debug_id }] },
    exception: { values: [{ type: "Error", value: "probe failure", stacktrace: { frames: [
      { filename, function: "a", lineno: line + 1, colno: start + 14 },
      { filename, function: "b", lineno: line + 1, colno: start + 31 },
    ] } }] },
  });
  step = "send monitor check-in";
  send("check_in", {
    check_in_id: randomUUID(), monitor_slug: MONITOR, status: "ok",
    monitor_config: { schedule: { type: "crontab", value: "0 2 * * *" } },
  });
} catch {
  console.error("cli failed to " + step);
  process.exitCode = 1;
}
