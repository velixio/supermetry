type Upload = { text: string; trigger: string | null; page: string | null; sequence: string | null; version: string | null };

let uploads: Upload[] = [];
let starts = 0;
// What was asked at each start, and the answers of the next ones, over the usual one.
let started: Array<{ u?: string; c?: boolean }> = [];
let settings: Array<{ status?: number; m?: string; v?: string; mask?: boolean }> = [];
let cssPuts: Array<{ hash: string; text: string }> = [];
let failCSSPut = false;
// Answers of the next parts that are not stored; 0 closes the connection.
let answers: number[] = [];
let refused: Array<{ status: number; at: number }> = [];

// How late the requests of the recorder arrive and are answered, in milliseconds.
const delay = Number(process.env.REPLAY_TEST_DELAY ?? 0);

const root = import.meta.dir + "/../../../tracker";
const tracker = await Bun.file(root + "/tracker.full.min.js").text();

function fixture(pathname: string): Response {
  const consentRequired = pathname.startsWith("/consent-required");
  const replayConsent = pathname.endsWith("always") ? "always" : consentRequired ? "auto" : "never";
  const hugeDOM = pathname === "/trigger/huge" ? `<div>${"large-dom-text".repeat(440_000)}</div>` : "";
  const largeCSS = pathname.startsWith("/full/css")
    ? `<style>${Array.from({ length: 8_000 }, (_, index) => `.fixture-${index}{color:#123456;background:#abcdef}`).join("")}</style>`
    : "";
  return new Response(`<!doctype html>
    <html><head>${largeCSS}</head><body>
      ${hugeDOM}
      <input id="password" type="password">
      <input id="card" autocomplete="cc-number">
      <input id="ordinary" type="text">
      <script data-site="abc123def456" data-allow-localhost data-replay="${replayConsent}"${consentRequired ? ` data-consent="required"` : ""} src="/tracker.js"></script>
      <p id="ready">${pathname}</p>
    </body></html>`, { headers: { "Content-Type": "text/html" } });
}

Bun.serve({
  hostname: "127.0.0.1",
  port: Number(process.env.REPLAY_TEST_PORT ?? 4177),
  async fetch(request) {
    if (!delay || !new URL(request.url).pathname.startsWith("/api/")) return answer(request);
    await Bun.sleep(delay);
    const response = await answer(request);
    await Bun.sleep(delay);
    return response;
  },
});

async function answer(request: Request): Promise<Response> {
  const url = new URL(request.url);
  if (url.pathname === "/health") return new Response("ok");
  if (url.pathname === "/tracker.js") {
    return new Response(tracker, { headers: { "Content-Type": "application/javascript" } });
  }
  if (url.pathname === "/replay.js") {
    const file = Bun.file(import.meta.dir + "/../dist/replay.js");
    return file.exists() ? new Response(file, { headers: { "Content-Type": "application/javascript" } }) : new Response("missing", { status: 404 });
  }
  if (url.pathname === "/api/replay/start" && request.method === "POST") {
    starts++;
    const body = await request.json() as { u?: string; c?: boolean };
    started.push(body);
    const { status, ...changed } = settings.shift() ?? {};
    if (status) return new Response(null, { status });
    failCSSPut = body.u?.includes("/css-fail") ?? false;
    const mode = body.u?.includes("/trigger") ? "trigger" : "full";
    return Response.json({
      m: mode,
      v: "test-policy",
      mask: body.u?.includes("/masked") ?? false,
      t: { e: true, r: true, u: body.u?.includes("/url-spa") ? ["*checkout*"] : [], x: !body.u?.includes("/manual-off") },
      ...changed,
    });
  }
  if (url.pathname === "/api/replay/chunk" && request.method === "POST") {
    const compressed = new Uint8Array(await request.arrayBuffer());
    const status = answers.shift();
    if (status !== undefined) {
      refused.push({ status, at: Date.now() });
      return status ? new Response(null, { status }) : Response.error();
    }
    uploads.push({
      text: new TextDecoder().decode(Bun.gunzipSync(compressed)),
      trigger: url.searchParams.get("t"),
      page: url.searchParams.get("p"),
      sequence: url.searchParams.get("q"),
      version: url.searchParams.get("v"),
    });
    return new Response(null, { status: 202 });
  }
  if (url.pathname.startsWith("/api/replay/css/") && request.method === "PUT") {
    const compressed = new Uint8Array(await request.arrayBuffer());
    cssPuts.push({
      hash: url.pathname.slice("/api/replay/css/".length),
      text: new TextDecoder().decode(Bun.gunzipSync(compressed)),
    });
    return new Response(null, { status: url.searchParams.get("s") === "abc123def456" && !failCSSPut ? 201 : 503 });
  }
  if (url.pathname === "/test/reset" && request.method === "POST") {
    uploads = [];
    starts = 0;
    started = [];
    settings = [];
    cssPuts = [];
    failCSSPut = false;
    answers = [];
    refused = [];
    return new Response(null, { status: 204 });
  }
  if (url.pathname === "/test/state") return Response.json({ uploads, starts, started, cssPuts, refused });
  if (url.pathname === "/test/answers" && request.method === "POST") {
    answers = await request.json() as number[];
    return new Response(null, { status: 204 });
  }
  if (url.pathname === "/test/settings" && request.method === "POST") {
    settings = await request.json() as typeof settings;
    return new Response(null, { status: 204 });
  }
  if (["/full", "/full/masked", "/full/css", "/full/css-fail", "/trigger", "/save-data", "/consent-always", "/consent-required", "/consent-required/always", "/consent-required/trigger", "/trigger/manual-off", "/trigger/url-spa", "/trigger/huge"].includes(url.pathname)) return fixture(url.pathname);
  return new Response("not found", { status: 404 });
}
