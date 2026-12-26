import { record, type eventWithTime } from "rrweb";

import { isSecretField, maskEvent, plainAddress } from "./mask";

type ReplayConfig = {
  s: string;
  o: string;
  // Neutral base (<origin>/e/<site>) when the tracker posts to the site's
  // neutral path; uploads then avoid the classic "replay" URLs.
  p?: string;
  v?: string;
};

type StartResponse = {
  m: "full" | "trigger" | "off";
  mask: boolean;
  v: string;
  t: { e: boolean; r: boolean; u: string[]; x: boolean };
};

declare global {
  interface Window {
    supermetry?: {
      _replay?: ReplayConfig;
      _replayTrigger?: string;
      _replayDenied?: number | boolean;
      // The project has asked for masking during this page load.
      _replayMasked?: boolean;
      _replayConsent?: boolean;
      _allowed?: () => boolean;
      _replayStop?: () => void;
      replay?: { trigger(reason?: string): void };
    };
  }
}

const supermetry = window.supermetry;
const config = supermetry?._replay;
const endpoint = (classic: string, neutral: string) => (config?.p ? config.p + neutral : config?.o + classic);

if (supermetry && config) void start(supermetry, config);

let attempts = 0;

// The server refused a part because its settings have changed. The recording has ended and
// left nothing behind; this asks for the new settings, a few times at most. The pause is at
// random, because many pages learn of a change at once, and long enough for every server to
// know the change.
function startAgain(supermetry: NonNullable<Window["supermetry"]>, config: ReplayConfig, refused: string) {
  if (++attempts > 3) return;
  let due = false;
  const go = () => {
    if (!due || document.hidden) return;
    document.removeEventListener("visibilitychange", go);
    removeEventListener("pagehide", end);
    // The tracker looks at the connection when a page loads.
    const { saveData, effectiveType } = (navigator as Navigator & { connection?: { saveData?: boolean; effectiveType?: string } }).connection ?? {};
    if (!allowed(supermetry) || saveData || /^(slow-)?2g$/.test(effectiveType!)) end();
    else void start(supermetry, config, refused);
  };
  const timer = setTimeout(() => { due = true; go(); }, 35_000 + Math.random() * 60_000);
  const end = () => {
    clearTimeout(timer);
    document.removeEventListener("visibilitychange", go);
    removeEventListener("pagehide", end);
    if (supermetry._replay === config) forget(supermetry);
  };
  document.addEventListener("visibilitychange", go);
  addEventListener("pagehide", end);
  supermetry._replayTrigger = undefined;
  // As long as _replay is set, the tracker does not load a second recorder.
  supermetry._replay = config;
  supermetry._replayStop = end;
}

// Lets the tracker start a recorder again when the visitor allows it.
function forget(supermetry: NonNullable<Window["supermetry"]>) {
  supermetry._replay = supermetry._replayStop = undefined;
}

// refused is the version of the settings that the server no longer takes, if there was one.
async function start(supermetry: NonNullable<Window["supermetry"]>, config: ReplayConfig, refused?: string) {
  if (!allowed(supermetry)) {
    // The visitor withdrew the consent while the script was loading. A later consent starts anew.
    forget(supermetry);
    return;
  }
  let response: Response | undefined;
  try {
    response = await fetch(endpoint("/api/replay/start", "/s") + "?r=2", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ s: config.s, u: plainAddress(location.href), c: !!supermetry._replayConsent }),
    });
  } catch {
    // no answer
  }
  if (supermetry._replay !== config) return; // the visitor changed the consent meanwhile
  if (!response?.ok) {
    forget(supermetry);
    if (refused && (!response || response.status >= 500 || response.status === 429)) startAgain(supermetry, config, refused);
    return;
  }

  const startConfig = await response.json() as StartResponse;
  // Before every other decision: also a page that is not recorded now can be recorded later.
  if (startConfig.mask) supermetry._replayMasked = true;
  if (supermetry._replay !== config) return;
  if (startConfig.m === "off") {
    if (refused) forget(supermetry);
    return;
  }
  // This server does not know the change yet.
  if (startConfig.v === refused) {
    startAgain(supermetry, config, refused);
    return;
  }
  if (!allowed(supermetry)) {
    supermetry._replay = undefined;
    return;
  }

  // What the visitor has typed under masking can still be on the page. So the page is recorded
  // without masking only after the next page load. The mark is on the page, because the tracker
  // loads a new recorder when the visitor withdraws the consent and gives it again.
  if (!startConfig.mask && supermetry._replayMasked) {
    // Nothing ends this quiet: _replay stays set, so the tracker loads no other recorder.
    supermetry._replayStop = undefined;
    return;
  }

  config.v = startConfig.v;
  let mode = startConfig.m;
  let sequence = 0;
  let firstChunk = true;
  let stopped = false;
  let totalBytes = 0;
  let pending: eventWithTime[] = [];
  let pendingBytes = 0;
  const recordedAt = Date.now();
  let ringSegments: eventWithTime[][] = [[]];
  let ringSizes = [0];
  let ringStarted = recordedAt;
  let ringMeta: eventWithTime | undefined;
  let checkpointing = false;
  let flushChain = Promise.resolve();
  let cancelUploads = false;
  let interval: ReturnType<typeof setInterval> | undefined;
  let lastActivity = recordedAt;
  let eventChain = Promise.resolve();
  const sentCSS = new Set<string>();
  // After a failed upload, what follows cannot be played without the lost part. So nothing
  // is kept until a new snapshot, which is taken after a pause.
  let paused = false;
  let failures = 0;
  let refusals = 0;
  let lostTrigger: string | undefined;

  const maskInputFn = (text: string, element: HTMLElement) =>
    startConfig.mask || isSecretField(element) ? "*".repeat(text.length) : text;

  let stop: ReturnType<typeof record>;
  stop = record({
    emit(event) {
      if (stopped || !allowed(supermetry)) return;
      maskEvent(event, startConfig.mask);
      eventChain = eventChain.then(async () => {
        if (cancelUploads || !allowed(supermetry)) return;
        await deduplicateSnapshotCSS(event, sentCSS, config, supermetry, () => !cancelUploads && allowed(supermetry));
        if (cancelUploads || !allowed(supermetry)) return;
        acceptEvent(event);
      });
    },
    sampling: { mousemove: 100, scroll: 150, input: "last" },
    recordCanvas: false,
    inlineImages: false,
    collectFonts: false,
    checkoutEveryNms: 300_000,
    // Not maskAllInputs: rrweb then takes its own list of types, which has no hidden fields.
    maskTextSelector: startConfig.mask ? "*" : undefined,
    maskInputOptions: {
      color: true, date: true, "datetime-local": true, email: true, hidden: true,
      month: true, number: true, password: true, range: true, search: true,
      select: true, tel: true, text: true, textarea: true, time: true, url: true, week: true,
    },
    maskInputFn,
  });
  if (stopped) {
    stop?.();
    return;
  }

  function acceptEvent(event: eventWithTime) {
    if (cancelUploads || !allowed(supermetry)) { halt(false, true); return; }
    if (Date.now() - recordedAt >= 30 * 60_000 || Date.now() - lastActivity >= 2 * 60_000 || totalBytes >= 5 * 1024 * 1024) {
      halt(true);
      return;
    }

    const size = JSON.stringify(event).length + 1;
    if (mode === "trigger") {
      if (size > 5 * 1024 * 1024) {
        halt(false, true);
        return;
      }
      if (event.type === 4) ringMeta = event;
      const ringBytes = ringSizes.reduce((sum, bytes) => sum + bytes, 0);
      if (!checkpointing && (Date.now() - ringStarted >= 60_000 || ringBytes + size > 5 * 1024 * 1024)) {
        checkpointing = true;
        ringStarted = Date.now();
        ringSegments.push([]);
        ringSizes.push(0);
        if (ringMeta) addToRing({ ...ringMeta, timestamp: event.timestamp });
        record.takeFullSnapshot();
        checkpointing = false;
        while (ringSegments.length > 2 || ringSegments.length > 1 && ringSizes.reduce((sum, bytes) => sum + bytes, 0) > 5 * 1024 * 1024) {
          ringSegments.shift();
          ringSizes.shift();
        }
        if (ringSizes.reduce((sum, bytes) => sum + bytes, 0) > 5 * 1024 * 1024) halt(false, true);
        return;
      }
      addToRing(event, size);
      return;
    }

    if (paused) return;
    pending.push(event);
    pendingBytes += size;
    if (pendingBytes >= 64 * 1024) queueFlush(false);
  }

  function addToRing(event: eventWithTime, size = JSON.stringify(event).length + 1) {
    ringSegments[ringSegments.length - 1].push(event);
    ringSizes[ringSizes.length - 1] += size;
  }

  function queueFlush(keepalive: boolean, trigger?: string, events?: eventWithTime[]) {
    if (paused) return;
    const readyEvents = eventChain;
    const startsPage = firstChunk;
    firstChunk = false;
    flushChain = Promise.all([flushChain, readyEvents]).then(async () => {
      if (paused) {
        firstChunk ||= startsPage;
        return;
      }
      const batch = events ?? pending;
      if (!events) {
        pending = [];
        pendingBytes = 0;
      }
      if (!batch.length) return;
      const plain = batch.map((event) => JSON.stringify(event)).join("\n") + "\n";
      const compressed = await gzip(plain);
      if (cancelUploads || !allowed(supermetry)) return;
      if (totalBytes + compressed.byteLength > 5 * 1024 * 1024) {
        halt(false, true);
        return;
      }
      const query = new URLSearchParams({
        s: config.s,
        q: String(sequence++),
        p: startsPage ? "1" : "0",
        c: supermetry._replayConsent ? "1" : "0",
        v: startConfig.v,
      });
      if (trigger) query.set("t", trigger);
      totalBytes += compressed.byteLength;
      const response = await fetch(endpoint("/api/replay/chunk", "/c") + "?" + query, {
        method: "POST",
        headers: { "Content-Type": "application/octet-stream" },
        body: compressed,
        keepalive,
      }).catch(() => undefined);
      // 403 means that the settings are others now. A recording that has ended stays so.
      if (response?.status === 403) {
        const running = !stopped;
        halt(false, true);
        if (running) startAgain(supermetry, config, startConfig.v);
        return;
      }
      if (response?.ok) {
        failures = 0;
        return;
      }
      pause(startsPage, trigger, response?.status);
    });
  }

  function pause(startsPage: boolean, trigger?: string, status?: number) {
    if (stopped) return;
    // The server is there, but does not take the part. A new page helps if it does not
    // know the recording.
    const refused = status !== undefined && status < 500 && status !== 429;
    if (refused && ++refusals > 3) {
      halt(false, true);
      return;
    }
    paused = true;
    pending = [];
    pendingBytes = 0;
    firstChunk ||= startsPage || refused;
    lostTrigger ??= trigger;
    // At random, because after a restart of the server all visitors come back at once.
    const wait = Math.min(5_000 * 2 ** failures++, 60_000) * (0.5 + Math.random());
    setTimeout(() => {
      if (stopped || !allowed(supermetry)) return;
      paused = false;
      record.takeFullSnapshot();
      queueFlush(false, lostTrigger);
      lostTrigger = undefined;
    }, wait);
  }

  function queueBatches(events: eventWithTime[], keepalive: boolean, trigger?: string) {
    let batch: eventWithTime[] = [];
    let bytes = 0;
    for (const event of events) {
      const size = JSON.stringify(event).length + 1;
      if (batch.length && bytes + size > 64 * 1024) {
        queueFlush(keepalive, trigger, batch);
        trigger = undefined;
        batch = [];
        bytes = 0;
      }
      batch.push(event);
      bytes += size;
    }
    queueFlush(keepalive, trigger, batch);
  }

  function halt(flush: boolean, discard = false) {
    if (discard) { cancelUploads = true; pending = []; pendingBytes = 0; ringSegments = [[]]; ringSizes = [0]; }
    if (stopped) return;
    if (flush && mode === "full") queueFlush(true);
    if (discard) cancelUploads = true;
    stopped = true;
    if (discard) {
      pending = [];
      pendingBytes = 0;
    }
    ringSegments = [[]];
    ringSizes = [0];
    stop?.();
    if (interval) clearInterval(interval);
    if (discard) {
      supermetry._replay = undefined;
      supermetry._replayStop = undefined;
    }
  }

  function trigger(reason = "manual") {
    if (!allowed(supermetry)) { halt(false, true); return; }
    if (stopped || mode !== "trigger") return;
    const buffered = ringSegments.flat();
    ringSegments = [[]];
    ringSizes = [0];
    mode = "full";
    queueBatches(buffered, false, reason);
  }

  supermetry.replay = { trigger: (reason) => { if (startConfig.t.x) trigger(reason); } };
  supermetry._replayStop = () => halt(false, true);
  if (supermetry._replayTrigger && startConfig.t.x) trigger(supermetry._replayTrigger);

  if (startConfig.t.e) {
    addEventListener("error", () => trigger("error"));
    addEventListener("unhandledrejection", () => trigger("error"));
  }
  if (startConfig.t.r) {
    const clicks: Array<{ x: number; y: number; at: number }> = [];
    addEventListener("click", (event) => {
      lastActivity = Date.now();
      clicks.push({ x: event.clientX, y: event.clientY, at: lastActivity });
      while (clicks.length && lastActivity - clicks[0].at > 1_000) clicks.shift();
      if (clicks.length >= 3) {
        const first = clicks[clicks.length - 3];
        const near = clicks.slice(-3).every((click) => Math.hypot(click.x - first.x, click.y - first.y) <= 30);
        if (near) trigger("rage-click");
      }
    }, { passive: true });
  }
  for (const event of ["pointerdown", "keydown", "scroll"] as const) {
    addEventListener(event, () => { lastActivity = Date.now(); }, { passive: true });
  }
  const matchesURLTrigger = () => startConfig.t.u.some((pattern) => glob(pattern).test(location.href));
  if (matchesURLTrigger()) trigger("url");

  let pageURL = location.href;
  const navigate = () => {
    if (stopped) return;
    if (location.href === pageURL) return;
    if (mode === "full") queueFlush(false);
    firstChunk = true;
    pageURL = location.href;
    record.takeFullSnapshot();
    if (matchesURLTrigger()) trigger("url");
  };
  for (const method of ["pushState", "replaceState"] as const) {
    const original = history[method];
    history[method] = function (...args: Parameters<History[typeof method]>) {
      const result = original.apply(history, args);
      navigate();
      return result;
    };
  }
  addEventListener("popstate", navigate);

  interval = setInterval(() => {
    if (Date.now() - recordedAt >= 30 * 60_000 || Date.now() - lastActivity >= 2 * 60_000) {
      halt(true);
      return;
    }
    queueFlush(false);
  }, 10_000);
  document.addEventListener("visibilitychange", () => {
    if (document.hidden && mode === "full") queueFlush(true);
  });
  addEventListener("pagehide", () => {
    if (mode === "trigger") {
      halt(false);
      return;
    }
    queueFlush(true);
    halt(false);
  }, { once: true });
}

async function gzip(text: string): Promise<Uint8Array> {
  const stream = new Blob([text]).stream().pipeThrough(new CompressionStream("gzip"));
  return new Uint8Array(await new Response(stream).arrayBuffer());
}

type SnapshotNode = {
  attributes?: Record<string, unknown>;
  childNodes?: SnapshotNode[];
};

async function deduplicateSnapshotCSS(event: eventWithTime, sent: Set<string>, config: ReplayConfig, supermetry: NonNullable<Window["supermetry"]>, canUpload: () => boolean) {
  if (event.type !== 2) return;
  const root = (event.data as { node?: SnapshotNode }).node;
  if (!root) return;
  const nodes: SnapshotNode[] = [root];
  while (nodes.length) {
    const node = nodes.pop()!;
    if (node.childNodes) nodes.push(...node.childNodes);
    const css = node.attributes?._cssText;
    if (typeof css !== "string" || css.length <= 1024) continue;
    try {
      const hash = await sha256hex(css);
      if (!sent.has(hash)) {
        const body = await gzip(css);
        if (!canUpload()) return;
        const response = await fetch(endpoint("/api/replay/css/", "/k/") + hash + "?s=" + encodeURIComponent(config.s) + "&c=" + (supermetry._replayConsent ? "1" : "0") + "&v=" + encodeURIComponent(config.v || ""), {
          method: "PUT",
          headers: { "Content-Type": "application/gzip" },
          body,
        });
        if (!response.ok) continue;
        sent.add(hash);
      }
      node.attributes!._cssRef = hash;
      delete node.attributes!._cssText;
    } catch {
      // Keep the stylesheet inline so recording remains playable.
    }
  }
}

async function sha256hex(value: string): Promise<string> {
  const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(value));
  return Array.from(new Uint8Array(digest), (byte) => byte.toString(16).padStart(2, "0")).join("");
}

function glob(pattern: string): RegExp {
  const escaped = pattern.replace(/[.+?^${}()|[\]\\]/g, "\\$&").replaceAll("*", ".*");
  return new RegExp("^" + escaped + "$");
}

function allowed(supermetry: NonNullable<Window["supermetry"]>): boolean {
  return !supermetry._replayDenied && !(navigator as Navigator & { globalPrivacyControl?: boolean }).globalPrivacyControl && navigator.doNotTrack !== "1" && (supermetry._allowed?.() ?? true);
}
