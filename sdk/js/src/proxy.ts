import { DEFAULT_HOST } from "./host.js";

export interface ProxyOptions {
  /** Supermetry origin to forward to. Defaults to Supermetry Cloud. */
  host?: string;
  /** Upstream SUPERMETRY_TRACKER_PATH. Browser routes stay under /js/. */
  trackerPath?: string;
  /** Upstream SUPERMETRY_EVENT_PATH. */
  eventPath?: string;
  getClientIp?: (request: Request) => string | null | undefined;
  /**
   * Supermetry Cloud first-party proxy key for this site (`smpk_…`). With it,
   * tracking requests carry the visitor's address so Cloud counts real
   * visitors instead of your server. Keep it server-side; never expose it.
   * Requires `getClientIp`: return the visitor's address from a source your
   * platform controls (for example `x-real-ip` on Vercel, or the last
   * `X-Forwarded-For` hop your own nginx adds), never a header a browser can set.
   */
  proxyKey?: string;
  fetch?: typeof fetch;
}

export type ProxyHandler = (request: Request) => Promise<Response>;

const eventsPath = "/api/public/v1/events";
const attributionPath = "/api/public/v1/attribution";
const forwardedRequestHeaders = ["user-agent", "content-type", "origin", "referer", "dnt", "sec-gpc", "accept-language"];
const forwardedResponseHeaders = ["content-type", "cache-control", "etag", "last-modified", "retry-after"];

export function clientIp(request: Request): string | undefined {
  const forwarded = request.headers.get("x-forwarded-for")?.split(",")[0]?.trim();
  return forwarded || request.headers.get("x-real-ip")?.trim() || undefined;
}

// Upload caps, comfortably above core's own (events 8 KiB, replay start 4 KiB,
// chunk 256 KiB, stylesheet 1 MiB) so the proxy never refuses what core accepts.
const maxEventBytes = 64 * 1024;
const maxReplayBytes = 2 * 1024 * 1024;

class TooLarge extends Error {}

// Reads at most max bytes from the body, counting while streaming so a missing
// or false Content-Length cannot make the proxy buffer more.
async function readLimited(request: Request, max: number): Promise<Uint8Array> {
  const declared = Number(request.headers.get("content-length"));
  if (declared > max) throw new TooLarge();
  if (!request.body) return new Uint8Array(0);
  const parts: Uint8Array[] = [];
  let total = 0;
  const reader = request.body.getReader();
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    total += value.byteLength;
    if (total > max) {
      await reader.cancel().catch(() => undefined);
      throw new TooLarge();
    }
    parts.push(value);
  }
  const out = new Uint8Array(total);
  let offset = 0;
  for (const part of parts) {
    out.set(part, offset);
    offset += part.byteLength;
  }
  return out;
}

function copyHeaders(from: Headers, names: string[]): Headers {
  const headers = new Headers();
  for (const name of names) {
    const value = from.get(name);
    if (value !== null) headers.set(name, value);
  }
  return headers;
}

function upstreamScript(pathname: string, trackerPath: string): string | undefined {
  const file = pathname.match(/\/js\/([\w.-]+\.js)$/)?.[1];
  if (!file) return;
  if (file === "script.js") return trackerPath;
  if (file === "script.full.js") return trackerPath.replace(/\.js$/, "") + ".full.js";
  // A root tracker must never expose unrelated application assets.
  if (trackerPath !== "/js/script.js" && !/^[a-z0-9]{12}\.js$/.test(file)) return;
  return trackerPath.slice(0, trackerPath.lastIndexOf("/") + 1) + file;
}

export function createProxyHandler(options: ProxyOptions = {}): ProxyHandler {
  const host = (options.host || DEFAULT_HOST).replace(/\/+$/, "");
  const send = options.fetch ?? fetch;
  if (options.proxyKey && !options.getClientIp) {
    throw new Error("createProxyHandler: proxyKey requires getClientIp, returning the visitor address from a trusted source");
  }
  const getClientIp = options.getClientIp ?? clientIp;

  return async (request) => {
    const { pathname, search } = new URL(request.url);
    const read = request.method === "GET" || request.method === "HEAD";
    const isEvent = request.method === "POST" && pathname.endsWith(eventsPath);
    // Stripe attribution ids are bound to the visitor's address and browser,
    // so they must come through the same proxy as the events.
    const isAttribution = request.method === "POST" && pathname.endsWith(attributionPath);
    const script = read && upstreamScript(pathname, options.trackerPath ?? "/js/script.js");
    // Session replay: the recorder script and its uploads, kept next to the
    // events endpoint (so under the same path prefix).
    const isRecorder = read && pathname.endsWith("/replay.js");
    const replay = pathname.match(/\/api\/replay\/(start|chunk|css\/[0-9a-f]+)$/);
    const isReplay = replay !== null && (replay[1].startsWith("css/") ? request.method === "PUT" : request.method === "POST");
    if (!isEvent && !isAttribution && !script && !isRecorder && !isReplay) return new Response("Not Found", { status: 404 });

    const target = isEvent
      ? `${host}${options.eventPath ?? eventsPath}`
      : isAttribution
        ? `${host}${attributionPath}`
        : script
        ? `${host}${script}${search}`
        : isRecorder
          ? `${host}/replay.js${search}`
          : `${host}/api/replay/${replay![1]}${search}`;
    const upload = isEvent || isAttribution || isReplay;
    let body: string | ArrayBuffer | undefined;
    if (upload) {
      const max = isEvent || isAttribution || replay![1] === "start" ? maxEventBytes : maxReplayBytes;
      try {
        const bytes = await readLimited(request, max);
        body = isEvent || isAttribution ? new TextDecoder().decode(bytes) : (bytes.buffer.slice(bytes.byteOffset, bytes.byteOffset + bytes.byteLength) as ArrayBuffer);
      } catch (err) {
        if (!(err instanceof TooLarge)) throw err;
        return new Response("Payload Too Large", { status: 413, headers: { "cache-control": "no-store" } });
      }
    }
    const headers = copyHeaders(request.headers, forwardedRequestHeaders);
    const ip = getClientIp(request);
    if (ip) headers.set("x-forwarded-for", ip);
    if (options.proxyKey && ip && upload) {
      headers.set("x-supermetry-proxy-key", options.proxyKey);
      headers.set("x-supermetry-client-ip", ip);
    }

    try {
      const upstream = await send(target, {
        method: request.method,
        headers,
        body,
        cache: upload ? "no-store" : undefined,
        redirect: "manual",
      });
      const responseHeaders = copyHeaders(upstream.headers, forwardedResponseHeaders);
      if (upload) responseHeaders.set("cache-control", "no-store");
      return new Response(request.method === "HEAD" ? null : upstream.body, {
        status: upstream.status,
        headers: responseHeaders,
      });
    } catch {
      return new Response("Bad Gateway", { status: 502, headers: { "cache-control": "no-store" } });
    }
  };
}
