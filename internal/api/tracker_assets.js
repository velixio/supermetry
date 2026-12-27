import assert from "node:assert/strict";
import { runInNewContext } from "node:vm";
import { init } from "../../sdk/js/src/index.ts";

const assets = await Bun.stdin.json();
const automatic = { downloads: "File Download", outbound: "Outbound Link: Click", forms: "Form: Submit" };

const coreOptions = { api: "/collect", profiles: false, allowLocalhost: true, hash: true };
const restrictedSite = "abc123def456";

function check(mode, option, site) {
  const host = "https://analytics.example";
  const src = host + "/js/" + (mode.endsWith("site") ? site : "script") + ".js";
  const scripts = [];
  const payloads = [];
  const listeners = {};
  function listen(name, fn) {
    (listeners[name] ??= []).push(fn);
  }
  function fire(name, target) {
    for (const fn of listeners[name] || []) fn({ type: name, target });
  }
  function script() {
    return {
      dataset: {},
      hasAttribute(name) {
        return name.slice(5) in this.dataset;
      },
      setAttribute(name, value) {
        this.dataset[name.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase())] = value;
      },
      addEventListener(name, fn) {
        this["on" + name] = fn;
      },
      cloneNode() {
        return { ...script(), src: this.src, dataset: { ...this.dataset }, started: this.started };
      },
    };
  }
  const append = (s) => scripts.push(s);
  const document = {
    createElement: script,
    head: { append, appendChild: append },
    addEventListener: listen,
    querySelector: () => null,
    documentElement: { scrollHeight: 1000 },
  };
  const window = { filter: (event) => ({ ...event, props: { filtered: true } }) };
  const location = new URL(option === "allowLocalhost" ? "http://localhost/start" : "https://page.example/start");
  const endpoints = [];
  const context = {
    document,
    window,
    location,
    URL,
    navigator: {},
    history: {},
    crypto: {},
    screen: {},
    addEventListener: listen,
    scrollY: 0,
    innerHeight: 800,
    fetch: async (endpoint, request) => {
      endpoints.push(endpoint);
      payloads.push(JSON.parse(request.body));
    },
  };
  function load() {
    const s = (document.currentScript = scripts.shift());
    // Cloning an executing script copies its already-started flag.
    assert.ok(!s.started, "a previously executed script cannot run again");
    s.started = true;
    const url = new URL(s.src);
    const path = url.pathname + url.search;
    assert.ok(assets[path], path);
    runInNewContext(assets[path], context);
    s.onload?.();
  }
  const sdk = mode.startsWith("sdk");
  const value = coreOptions[option] ?? true;
  let api;
  if (sdk) {
    Object.assign(globalThis, { window, document });
    api = init({
      site,
      ...(mode === "sdk" ? { host } : { src }),
      [option]: option === "beforeSend" ? window.filter : value,
    });
    assert.equal(scripts[0].src, mode === "sdk" && !(option in coreOptions) ? host + "/js/script.full.js" : src);
  } else {
    const s = script();
    s.src = src + "?cache=1#tracker";
    s.nonce = "example";
    if (!mode.endsWith("site")) s.dataset.site = site;
    s.dataset[option] = option === "consent" ? "required" : option === "beforeSend" ? "filter" : String(value);
    append(s);
    load();
    api = window.supermetry;
  }
  if (option === "manual") api.pageview({ url: "/manual" });
  api.track("Early");
  if (option === "consent") {
    assert.equal(payloads.length, 0);
    api.consent(true);
  }
  if (sdk) load();
  if (option in coreOptions) assert.equal(scripts.length, 0);
  if (scripts.length) {
    if (!sdk) {
      assert.equal(scripts[0].nonce, "example");
      assert.equal(new URL(scripts[0].src).searchParams.get("cache"), "1");
    }
    load();
  }
  assert.equal(scripts.length, 0);
  assert.deepEqual(
    payloads.map((p) => p.name),
    ["pageview", "Early"],
  );
  assert.equal(payloads[0].site, site);
  if (option === "manual") assert.equal(payloads[0].url, "https://page.example/manual");
  if (option === "beforeSend") assert.ok(payloads.every((p) => p.props.filtered));
  if (option === "api") assert.deepEqual(endpoints, [value, value]);
  if (option === "profiles") {
    api.identify("visitor");
    api.track("Later");
    assert.equal(payloads.length, 3);
    assert.equal(payloads.at(-1).profile_id, undefined);
  }
  if (option === "hash") {
    location.hash = "next";
    fire("popstate"); // Browsers fire it for a new fragment too.
    assert.equal(payloads.filter((p) => p.name === "pageview").length, 2);
  }
  if (option in automatic) {
    const link = new URL(option === "downloads" ? "/a.pdf" : "https://external.example/", location);
    fire("click", { closest: () => link });
    fire("submit", { tagName: "FORM", getAttribute: () => null });
    assert.equal(
      payloads.filter((p) => p.name === automatic[option]).length,
      mode.endsWith("site") && site === restrictedSite ? 0 : 1,
    );
  }
}

for (const mode of ["snippet", "snippet-site", "sdk", "sdk-src", "sdk-site"]) {
  for (const option of [
    "manual",
    "consent",
    "beforeSend",
    ...Object.keys(automatic),
    ...Object.keys(coreOptions),
  ]) {
    for (const site of mode.endsWith("site") ? [restrictedSite, "abc123def457"] : [restrictedSite]) {
      try {
        check(mode, option, site);
      } catch (error) {
        console.error(mode, option, site, error.message);
        process.exitCode = 1;
      }
    }
  }
}
