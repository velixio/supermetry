import { buildFrames, parseV8Stack, scrubFrames } from "./frames.js";
import { detectPlatform } from "./platform.js";
import type { CaptureOptions, CrashFields, EventFields, Kind, Options, TagValue, TransportRequest, WireEvent } from "./types.js";

export const VERSION = "0.1.0";
const MAX_BATCH_EVENTS = 20;
const MAX_BODY_BYTES = 16 * 1024;
const BACKOFF_BASE_MS = 1000;
const BACKOFF_CAP_MS = 5 * 60 * 1000;
const DAY_MS = 86_400_000;
const enc = new TextEncoder();

const defaultTransport = async (req: TransportRequest, timeout: number) => {
  // Browsers before 2022 have no AbortSignal.timeout; there only the caller stops waiting.
  const signal = globalThis.AbortSignal?.timeout?.(Math.ceil(timeout));
  const res = await fetch(req.url, { method: "POST", headers: req.headers, body: req.body, signal });
  let body: string | undefined;
  try {
    body = await res.text();
  } catch {
    /* body is optional */
  }
  return { status: res.status, body };
};

function hex32(): string {
  const bytes = new Uint8Array(16);
  const c = (globalThis as any).crypto;
  if (c?.getRandomValues) c.getRandomValues(bytes);
  else for (let i = 0; i < 16; i++) bytes[i] = Math.floor(Math.random() * 256);
  return Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("");
}

function clip(s: string, max: number): string {
  return s.length > max ? s.slice(0, max) : s;
}

function cleanTags(tags: Record<string, TagValue> | undefined): Record<string, TagValue> | undefined {
  if (!tags) return undefined;
  const out: Record<string, TagValue> = {};
  let n = 0;
  for (const [k, v] of Object.entries(tags)) {
    if (n >= 20) break;
    if (typeof v === "string") {
      let s = v;
      while (enc.encode(s).length > 200) s = s.slice(0, s.length - 1);
      out[clip(k, 64)] = s;
    } else if (Number.isFinite(v) || typeof v === "boolean") out[clip(k, 64)] = v;
    else continue;
    n++;
  }
  return n ? out : undefined;
}

const EVENT_NAME = /^[A-Za-z0-9_.:$ -]+$/;

function clipBytes(s: string, max: number): string {
  while (enc.encode(s).length > max) s = s.slice(0, s.length - 1);
  return s;
}

/** Custom event props: string values only, no "$" keys (reserved), at most 20 keys. */
function cleanProps(props: Record<string, string> | undefined): Record<string, string> | undefined {
  if (!props) return undefined;
  const out: Record<string, string> = {};
  let n = 0;
  for (const [k, v] of Object.entries(props)) {
    if (n >= 20) break;
    if (typeof v !== "string" || !k || k.startsWith("$") || enc.encode(k).length > 64) continue;
    out[k] = clipBytes(v, 200);
    n++;
  }
  return n ? out : undefined;
}

export class Client {
  private opts: Required<Pick<Options, "maxQueue" | "flushIntervalMs" | "maxAgeDays">> & Options;
  private queue: WireEvent[] = [];
  private enabled: boolean;
  private closed = false;
  private sessionId: string | undefined;
  private failures = 0;
  private nextAttemptAt = 0;
  private inflight: Promise<void> | null = null;
  private ready: Promise<void> = Promise.resolve();
  private timer: ReturnType<typeof setInterval> | undefined;
  private platform = detectPlatform();
  private loading = false;
  private saving?: Promise<void>;
  private dirty = false;
  private now: () => number;
  private random: () => number;
  private sleep: (ms: number) => Promise<void>;

  constructor(options: Options) {
    this.opts = { maxQueue: 100, flushIntervalMs: 5000, maxAgeDays: 7, ...options };
    this.enabled = options.enabled ?? true;
    this.now = options.now ?? Date.now;
    this.random = options.random ?? Math.random;
    this.sleep = options.sleep ?? ((ms) => new Promise((r) => setTimeout(r, ms)));
    if (options.storage && this.enabled) {
      this.ready = this.restore();
    }
    if (this.opts.flushIntervalMs > 0) {
      this.timer = setInterval(() => void this.tick(), this.opts.flushIntervalMs);
      (this.timer as any)?.unref?.();
    }
  }

  setEnabled(on: boolean): void {
    this.enabled = on;
    if (!on) {
      this.loading = false;
      this.queue = [];
      this.persist();
    }
  }

  startSession(): void {
    if (!this.enabled || this.closed || this.sessionId) return;
    this.sessionId = hex32();
    this.enqueue("session", {});
  }

  captureException(err: unknown, options: CaptureOptions = {}): void {
    const isErr = err instanceof Error || (typeof err === "object" && err !== null && "stack" in err);
    const e = err as { name?: string; message?: string; stack?: string; constructor?: { name?: string } };
    let errorType = "Error";
    let frames = "";
    if (isErr) {
      const ctor = e.constructor?.name;
      errorType = ctor && ctor !== "Object" ? ctor : e.name || "Error";
      if (typeof e.stack === "string") {
        frames = buildFrames(parseV8Stack(e.stack, typeof e.message === "string" ? e.message : ""), this.opts.inApp);
      }
    }
    this.enqueue("error", { errorType, frames, handled: options.handled ?? true, level: options.level, tags: options.tags });
  }

  captureCrash(fields: CrashFields = {}): void {
    this.enqueue("crash", { handled: false, ...fields, level: "fatal" });
  }

  captureEvent(kind: Kind, fields: EventFields = {}): void {
    this.enqueue(kind, fields);
  }

  /**
   * Records a custom product event. The name (1 to 64 characters of letters,
   * digits and _.:$ - space, not starting with "$") and the install id are
   * required: a call the server would reject is ignored. Props are strings.
   * No user id is ever sent; the install id is the one given in the options.
   */
  track(name: string, props?: Record<string, string>): void {
    if (typeof name !== "string" || name.length > 64 || name.startsWith("$") || !EVENT_NAME.test(name)) return;
    if (!this.opts.installId) return;
    this.enqueue("event", { name, props: cleanProps(props) });
  }

  /** Records a screen view (1 to 200 bytes). Needs the install id, like track(). */
  screen(name: string, props?: Record<string, string>): void {
    if (typeof name !== "string" || !name || !this.opts.installId) return;
    this.enqueue("screen", { screen: clipBytes(name, 200), props: cleanProps(props) });
  }

  async flush(timeoutMs = 10_000): Promise<void> {
    if (!this.enabled || this.closed || timeoutMs <= 0) return;
    const deadline = performance.now() + timeoutMs;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const timeout = new Promise<void>((resolve) => {
      timer = setTimeout(resolve, timeoutMs);
    });
    try {
      await Promise.race([this.flushUntil(deadline), timeout]);
    } finally {
      clearTimeout(timer);
    }
  }

  private async flushUntil(deadline: number): Promise<void> {
    await this.ready;
    while (this.inflight && performance.now() < deadline) await this.inflight;
    if (this.enabled && !this.closed && this.queue.length && performance.now() < deadline) {
      this.inflight = this.drain(deadline, true).finally(() => (this.inflight = null));
      await this.inflight;
    }
    while (this.saving && performance.now() < deadline) await this.saving;
  }

  async shutdown(timeoutMs = 10_000): Promise<void> {
    if (this.timer) clearInterval(this.timer);
    await this.flush(timeoutMs);
    this.closed = true;
  }

  private async tick(): Promise<void> {
    await this.ready;
    if (this.inflight || !this.enabled || this.closed || !this.queue.length || this.now() < this.nextAttemptAt) return;
    this.inflight = this.drain(performance.now() + 10_000, false).finally(() => (this.inflight = null));
    await this.inflight;
  }

  private enqueue(kind: Kind, f: EventFields): void {
    if (!this.enabled || this.closed) return;
    const o = this.opts;
    const e: WireEvent = {
      id: hex32(),
      ts: this.now(),
      kind,
      release: clip(o.release, 64),
      platform: this.platform.platform,
      arch: this.platform.arch,
      runtime: this.platform.runtime,
    };
    const osv = o.osVersion ?? this.platform.osVersion;
    if (osv) e.os_version = clip(osv, 32);
    if (o.build) e.build = clip(o.build, 64);
    if (o.environment) e.environment = clip(o.environment, 32);
    if (o.installId) e.install_id = clip(o.installId, 128);
    if (this.sessionId) e.session_id = this.sessionId;
    const dc = f.deviceClass ?? o.deviceClass;
    if (dc) e.device_class = clip(dc, 32);
    const product = kind === "screen" || kind === "event";
    if (product) {
      if (f.screen) e.screen = f.screen;
      if (f.name) e.name = f.name;
      if (f.props) e.props = f.props;
    } else if (kind !== "session") {
      e.level = f.level ?? (kind === "crash" ? "fatal" : "error");
      e.handled = f.handled ?? kind !== "crash";
    }
    if (f.errorType) e.error_type = clip(f.errorType, 64);
    if (f.exitReason) e.exit_reason = f.exitReason;
    if (f.signal) e.signal = f.signal;
    if (typeof f.exitCode === "number") e.exit_code = f.exitCode;
    if (f.frames) {
      const text = Array.isArray(f.frames) ? f.frames.join("\n") : f.frames;
      const scrubbed = scrubFrames(text);
      if (scrubbed) e.frames = scrubbed;
    }
    if (f.fingerprint) e.fingerprint = f.fingerprint;
    if (f.occurrences && f.occurrences > 1) e.occurrences = Math.floor(f.occurrences);
    const tags = cleanTags(f.tags);
    if (tags) e.tags = tags;
    this.queue.push(e);
    while (this.queue.length > o.maxQueue) this.drop([this.queue.shift()!], "queue_full");
    this.persist();
  }

  private drop(events: WireEvent[], reason: string): void {
    try {
      this.opts.onDrop?.(events, reason);
    } catch {
      /* hooks must not break the app */
    }
  }

  private async restore(): Promise<void> {
    this.loading = true;
    try {
      const result = this.opts.storage!.load();
      const events = Array.isArray(result) ? result : await result;
      if (!this.loading) return; // Disabled while loading.
      const valid = (events ?? [])
        .filter((e) => e && typeof e.id === "string" && typeof e.ts === "number")
        .map((e) => e.tags ? { ...e, tags: cleanTags(e.tags) } : e);
      this.queue = valid.concat(this.queue).slice(-this.opts.maxQueue);
    } catch {
      /* storage is best effort */
    } finally {
      this.loading = false;
      if (this.dirty) this.persist();
    }
  }

  private persist(): void {
    if (!this.opts.storage) return;
    if (this.loading || this.saving) {
      this.dirty = true;
      return;
    }
    this.dirty = false;
    try {
      const saved = this.opts.storage.save(this.queue.slice());
      if (saved) {
        this.saving = saved.catch(() => {}).finally(() => {
          this.saving = undefined;
          if (this.dirty) this.persist();
        });
      }
    } catch {
      /* storage is best effort */
    }
  }

  private nextBatch(): { events: WireEvent[]; body: string } | null {
    const prefix = `{"site":${JSON.stringify(this.opts.appId)},"events":[`;
    const suffix = "]}";
    let size = enc.encode(prefix + suffix).length;
    const picked: string[] = [];
    const events: WireEvent[] = [];
    for (const e of this.queue) {
      if (events.length >= MAX_BATCH_EVENTS) break;
      const json = JSON.stringify(e);
      const add = enc.encode(json).length + (events.length ? 1 : 0);
      if (size + add > MAX_BODY_BYTES) {
        if (!events.length) {
          this.queue.shift();
          this.drop([e], "too_large");
          this.persist();
          return this.nextBatch();
        }
        break;
      }
      size += add;
      picked.push(json);
      events.push(e);
    }
    return events.length ? { events, body: prefix + picked.join(",") + suffix } : null;
  }

  private backoffMs(): number {
    const base = Math.min(BACKOFF_CAP_MS, BACKOFF_BASE_MS * 2 ** Math.max(0, this.failures - 1));
    const jitter = 1 + (this.random() - 0.5) * 0.5;
    return Math.min(BACKOFF_CAP_MS, Math.round(base * jitter));
  }

  private async drain(deadline: number, wait: boolean): Promise<void> {
    while (this.enabled && !this.closed && this.queue.length && performance.now() < deadline) {
      const cutoff = this.now() - this.opts.maxAgeDays * DAY_MS;
      const old = this.queue.filter((e) => e.ts < cutoff);
      if (old.length) {
        this.queue = this.queue.filter((e) => e.ts >= cutoff);
        this.drop(old, "too_old");
        this.persist();
      }
      const batch = this.nextBatch();
      if (!batch) break;
      const ids = new Set(batch.events.map((e) => e.id));
      const remove = () => {
        this.queue = this.queue.filter((e) => !ids.has(e.id));
        this.persist();
      };
      let status = 0;
      let reply: string | undefined;
      try {
        const req = {
          url: this.opts.host.replace(/\/+$/, "") + "/api/public/v1/app-events",
          headers: {
            "Content-Type": "application/json",
            "X-Supermetry-Key": this.opts.ingestKey,
            "User-Agent": `supermetry-js/${VERSION}`,
          },
          body: batch.body,
        };
        const remaining = deadline - performance.now();
        if (remaining <= 0) return;
        const res = this.opts.transport ? await this.opts.transport(req) : await defaultTransport(req, remaining);
        status = res.status;
        reply = res.body;
      } catch {
        status = 0;
      }
      if (this.closed) return; // A replacement client may already own the storage.
      if (status >= 200 && status < 300) {
        this.failures = 0;
        remove();
        this.reportServerDrops(batch.events, reply);
      } else if (status >= 400 && status < 500 && status !== 429 && status !== 408) {
        remove();
        this.drop(batch.events, `http_${status}`);
      } else {
        this.failures++;
        const delay = this.backoffMs();
        this.nextAttemptAt = this.now() + delay;
        if (!wait || performance.now() + delay > deadline) return;
        await this.sleep(delay);
      }
    }
  }

  private reportServerDrops(events: WireEvent[], reply: string | undefined): void {
    if (!reply) return;
    try {
      const parsed = JSON.parse(reply) as { dropped?: { index: number; reason: string }[] };
      for (const d of parsed.dropped ?? []) {
        const ev = events[d.index];
        if (ev) this.drop([ev], String(d.reason));
      }
    } catch {
      /* ignore malformed replies */
    }
  }
}
