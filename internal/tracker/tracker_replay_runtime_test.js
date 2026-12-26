const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");

const source = fs.readFileSync(`${__dirname}/tracker.replay.js`, "utf8");

// Runs the replay loader with the given data-api value and returns where it
// loads replay.js from and the base the recorder posts to.
function load(api, href = "https://supermetry.com/page") {
  const appended = [];
  const dataset = {site: "abc123def456", replay: "always"};
  if (api !== undefined) dataset.api = api;
  const supermetry = {_allowed: () => true, _privacyState: true};
  const document = {
    currentScript: {dataset},
    createElement: () => ({}),
    head: {appendChild: (node) => appended.push(node)},
  };
  vm.runInNewContext(source, {
    window: {supermetry},
    document,
    navigator: {},
    location: {href},
    URL,
  });
  assert.equal(appended.length, 1, `replay.js not requested for data-api=${api}`);
  const result = {src: appended[0].src, base: supermetry._replay.o};
  if (supermetry._replay.p) result.neutral = supermetry._replay.p;
  return result;
}

// Default and direct events endpoints load replay from the origin.
assert.deepEqual(load(undefined), {src: "https://supermetry.com/replay.js?3", base: "https://supermetry.com"});
assert.deepEqual(load("https://app.supermetry.com/api/public/v1/events"), {src: "https://app.supermetry.com/replay.js?3", base: "https://app.supermetry.com"});

// A first-party proxy under a path prefix keeps the prefix.
assert.deepEqual(load("/sm/api/public/v1/events"), {src: "https://supermetry.com/sm/replay.js?3", base: "https://supermetry.com/sm"});
assert.deepEqual(load("https://supermetry.com/a/b/api/public/v1/events"), {src: "https://supermetry.com/a/b/replay.js?3", base: "https://supermetry.com/a/b"});
assert.deepEqual(load("/sm/api/public/v1/events/"), {src: "https://supermetry.com/sm/replay.js?3", base: "https://supermetry.com/sm"});

// A custom event path (SUPERMETRY_EVENT_PATH) has no known suffix: fall back to the origin.
assert.deepEqual(load("/a/e"), {src: "https://supermetry.com/replay.js?3", base: "https://supermetry.com"});

// The site's neutral events path loads the recorder from the neutral base and
// hands that base to the recorder; a custom path that merely contains /e/
// for another name stays classic.
assert.deepEqual(load("https://app.supermetry.com/e/abc123def456"), {src: "https://app.supermetry.com/e/abc123def456/r.js?3", base: "https://app.supermetry.com", neutral: "https://app.supermetry.com/e/abc123def456"});
assert.deepEqual(load("/sm/e/abc123def456/"), {src: "https://supermetry.com/sm/e/abc123def456/r.js?3", base: "https://supermetry.com", neutral: "https://supermetry.com/sm/e/abc123def456"});
assert.deepEqual(load("/e/collect"), {src: "https://supermetry.com/replay.js?3", base: "https://supermetry.com"});

// What the visitor said and what the page calls decide together whether a recording begins.
function decide(replay, consent) {
  const core = fs.readFileSync(`${__dirname}/tracker.js`, "utf8")
    .replace(/\/\*@full\*\/([\s\S]*?)\/\*@end\*\//g, "$1")
    .replace(/\/\*@core\*\/([\s\S]*?)\/\*@end\*\//g, "");
  const stopped = [], loaded = [];
  const dataset = {site: "abc123def456", replay, consent};
  const window = {};
  const context = {
    window, URL, localStorage: {}, crypto: {}, screen: {width: 1}, scrollY: 0, innerHeight: 1,
    navigator: {}, fetch: () => Promise.resolve(), addEventListener() {}, setTimeout,
    history: {pushState() {}, replaceState() {}},
    location: {hostname: "supermetry.com", href: "https://supermetry.com/page"},
    document: {
      currentScript: {dataset, hasAttribute: () => false}, referrer: "", hidden: false,
      documentElement: {scrollHeight: 1}, addEventListener() {},
      createElement: () => ({}), head: {appendChild: (node) => loaded.push(node)},
    },
  };
  vm.runInNewContext(core, context);
  const api = context.supermetry = window.supermetry;
  // The recorder: it can be stopped, and then another one can begin.
  api._replayStop = () => { if (api._replay) stopped.push(api._replay); api._replay = undefined; };
  vm.runInNewContext(source, context);
  return {api, recording: () => !!api._replay && !api._replayDenied, consented: () => !!api._replayConsent, loaded, stopped};
}
{
  const page = decide("always");
  assert.equal(page.recording(), false);
  page.api.optIn();
  assert.deepEqual([page.recording(), page.consented()], [false, false], "opting in is no consent");
  page.api.consent(true);
  assert.deepEqual([page.recording(), page.consented()], [true, true]);
  page.api.optOut();
  assert.deepEqual([page.recording(), page.consented()], [false, false], "an opt-out ends the recording");
  page.api.optIn();
  assert.deepEqual([page.recording(), page.consented()], [false, false], "the old consent does not come back");
  page.api.optOut();
  page.api.consent(true);
  assert.equal(page.recording(), false, "consent does not lift an opt-out");
  page.api.optIn();
  assert.deepEqual([page.recording(), page.consented()], [true, true], "a consent given after the opt-out counts");
}
{
  const page = decide("auto");
  assert.equal(page.recording(), true);
  page.api.optOut();
  assert.equal(page.recording(), false);
  page.api.optIn();
  assert.deepEqual([page.recording(), page.consented()], [true, false], "no consent was needed, and none is claimed");
  page.api.consent(false);
  page.api.optOut();
  page.api.optIn();
  assert.equal(page.recording(), false, "a no stays a no");
}
{
  const page = decide("auto", "required");
  page.api.optIn();
  page.api.optOut();
  page.api.optIn();
  assert.equal(page.recording(), false);
}
{
  const page = decide("auto", "required");
  assert.deepEqual([page.recording(), page.loaded.length], [false, 0]);
  page.api.consent(true);
  assert.deepEqual([page.recording(), page.consented(), page.loaded.length], [true, true, 1], "the first consent starts the recorder");
}
// The waiting page view goes through beforeSend while consent(true) runs. The last answer counts.
for (const consent of ["auto", "always"]) {
  const page = decide(consent, "required");
  let asked = 0;
  page.api.beforeSend = (event) => { asked++; page.api.consent(false); return event; };
  page.api.consent(true);
  assert.equal(asked, 1);
  assert.deepEqual([page.recording(), page.consented(), page.loaded.length, page.api._allowed()], [false, false, 0, false], "a consent withdrawn in beforeSend");
  page.api.beforeSend = undefined;
  page.api.consent(true);
  assert.deepEqual([page.recording(), page.consented(), page.loaded.length], [true, true, 1]);
}
// "never" on the tag of a page means no recording, whatever the page calls. So does a value nobody knows.
for (const value of ["never", "", "false", "true", "Auto"]) {
  const page = decide(value);
  assert.equal(page.recording(), false, `data-replay="${value}"`);
  page.api.optIn();
  page.api.consent(true);
  page.api.consent(true);
  assert.deepEqual([page.recording(), page.loaded.length], [false, 0], `data-replay="${value}" after consent`);
}

console.log("tracker replay runtime contract ok");
