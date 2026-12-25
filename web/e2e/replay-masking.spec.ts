import { expect, test, type Page } from "@playwright/test";
import { readFileSync } from "node:fs";
import { gunzipSync } from "node:zlib";

const recorder = readFileSync(new URL("../../internal/replay/static/dist/replay.js", import.meta.url), "utf8");

type Recorded = { type: number; data: Record<string, unknown> };

/** Records one page, with the answers of the server simulated, and returns the events of the uploads. */
async function recordPage(page: Page, mask: boolean, body: string, change?: () => void | Promise<void>, act?: (page: Page) => Promise<void>) {
  const events: Recorded[] = [];
  const starts: string[] = [];
  await page.addInitScript(() => Object.defineProperty(navigator, "webdriver", { get: () => false }));
  await page.route("https://site.test/**", async (route) => {
    const url = new URL(route.request().url());
    if (url.pathname === "/recorder.js") return route.fulfill({ contentType: "text/javascript", body: recorder });
    if (url.pathname === "/api/replay/start") {
      starts.push(route.request().postData() ?? "");
      return route.fulfill({ json: { m: "full", mask, v: "v", t: { e: false, r: false, u: [], x: false } } });
    }
    if (url.pathname === "/api/replay/chunk") {
      const text = gunzipSync(route.request().postDataBuffer()!).toString().trim();
      events.push(...text.split("\n").map((line) => JSON.parse(line) as Recorded));
      return route.fulfill({ status: 202 });
    }
    if (url.pathname === "/account") {
      return route.fulfill({ contentType: "text/html", body: `<!doctype html><html><head><title>T</title></head><body>${body}
        <script>window.supermetry={_replay:{s:"1",o:"https://site.test"}}</script><script src="/recorder.js"></script></body></html>` });
    }
    return route.fulfill({ status: 404, body: "" });
  });
  await page.goto("https://site.test/account?email=PAGEQUERY#PAGEHASH");
  await expect.poll(() => page.evaluate(() => typeof (window as typeof window & { supermetry?: { _replayStop?: unknown } }).supermetry?._replayStop)).toBe("function");
  if (change) await page.evaluate(change);
  if (act) await act(page);
  await page.waitForTimeout(100);
  await page.evaluate(() => dispatchEvent(new Event("pagehide")));
  await expect.poll(() => events.length).toBeGreaterThan(1);
  await page.waitForTimeout(100);
  return { events, starts, text: JSON.stringify(events) };
}

const secretFields = `
  <input type="hidden" value="SECRET-hidden">
  <input type="password" value="SECRET-password">
  <input type="password" id="emptied" value="SECRET-emptied">
  <input autocomplete="cc-number" value="SECRET-card">
  <input autocomplete="section-pay billing CC-CSC" value="SECRET-section-card">
  <input type="text" autocomplete="current-password" value="SECRET-shown-password">
  <input autocomplete="one-time-code" value="SECRET-code"><input autocomplete="one-time-code" id="code">
  <textarea autocomplete="cc-name">SECRET-card-area</textarea>
  <select autocomplete="cc-exp"><option>x<option selected value="chosen">y</select>
  <iframe srcdoc="<input type=hidden value=SECRET-frame><input type=password value=SECRET-frame-password>"></iframe>
  <script>
    document.getElementById("emptied").value = "";
    document.body.appendChild(document.createElement("div")).attachShadow({ mode: "open" }).innerHTML =
      '<input type=hidden value=SECRET-shadow><input type=password value=SECRET-shadow-password>';
  </script>
  <input type="password" id="toggle"><input type="hidden" id="late" value=""><input type="password" id="set">
  <iframe id="frame" srcdoc="<input type=hidden id=inner>"></iframe>`;

function changeSecrets() {
  const get = (id: string) => document.getElementById(id) as HTMLInputElement;
  get("late").setAttribute("value", "SECRET-late-attribute");
  get("late").value = "SECRET-late-property";
  get("set").value = "SECRET-set-property";
  get("toggle").type = "text";
  document.body.insertAdjacentHTML("beforeend", '<input type="hidden" value="SECRET-added"><input type="password" value="SECRET-added-password">');
  const inner = (document.getElementById("frame") as HTMLIFrameElement).contentDocument!.getElementById("inner") as HTMLInputElement;
  inner.setAttribute("value", "SECRET-frame-late");
}

async function typeSecrets(page: Page) {
  await page.locator("#code").pressSequentially("SECRET-typed-code");
  await page.locator("#toggle").fill("SECRET-typed-while-shown");
  await page.locator("#toggle").blur();
  await page.locator("#toggle").evaluate((element) => element.setAttribute("value", "SECRET-toggle-attribute"));
  // A new full snapshot, now that the field is a text field.
  await page.evaluate(() => history.pushState({}, "", "/account/next?code=PUSHQUERY"));
}

for (const mask of [false, true]) {
  test(`hidden, password and card fields are masked, masking ${mask ? "on" : "off"}`, async ({ page }) => {
    const { text } = await recordPage(page, mask, secretFields, changeSecrets, typeSecrets);
    expect(text.match(/SECRET[\w-]*/g)).toBeNull();
    expect(text).toContain("****");
    expect(text).not.toContain("srcdoc");
  });

  test(`the address of the page has no query string or fragment, masking ${mask ? "on" : "off"}`, async ({ page }) => {
    const { events, starts, text } = await recordPage(page, mask, "<p>x</p>", undefined, typePush);
    expect(events.filter((event) => event.type === 4).map((event) => event.data.href)).toEqual(["https://site.test/account", "https://site.test/account/next"]);
    expect(JSON.parse(starts[0]).u).toBe("https://site.test/account");
    expect(text + starts.join()).not.toMatch(/PAGEQUERY|PAGEHASH|PUSHQUERY/);
  });
}

async function typePush(page: Page) {
  await page.evaluate(() => history.pushState({}, "", "/account/next?code=PUSHQUERY#x"));
}

const types = ["text", "email", "tel", "url", "search", "number", "date", "datetime-local", "month", "week", "time", "color", "range", "checkbox", "radio", "submit", "button", "reset", "image", "unknown"];
const values: Record<string, string> = {
  number: "918273", date: "2031-07-19", "datetime-local": "2031-07-19T03:04", month: "2031-07", week: "2031-W29", time: "03:47", color: "#a1b2c3", range: "73",
};
const valueOf = (type: string) => values[type] ?? `PRIVATE-${type}`;
const allFields = types.map((type) => `<input type="${type}" value="${valueOf(type)}">`).join("") + `
  <textarea>PRIVATE-area</textarea>
  <select><option value="PRIVATE-option-a">PRIVATE one<option value="PRIVATE-option-b" selected label="PRIVATE-label">PRIVATE two</select>
  <datalist id="list"><option value="PRIVATE-suggestion"></datalist>
  <div contenteditable>PRIVATE-editable</div>
  <button value="PRIVATE-button-value" title="PRIVATE title" aria-label="PRIVATE label">PRIVATE button</button>
  <img alt="PRIVATE alt" src="/photo.png?size=2"><input placeholder="PRIVATE placeholder" aria-valuetext="PRIVATE valuetext" aria-description="PRIVATE description">
  <progress value="0.4242" max="1"></progress><meter value="0.5353"></meter><time datetime="2030-01-02">x</time>
  <p data-user="private@example.test" data-json='{"name":"PRIVATE"}' x-data="PRIVATE data">PRIVATE text</p><!-- PRIVATE comment -->
  <meta itemprop="name" content="PRIVATE content">
  <a href="mailto:private@example.test">m</a><a href="tel:+4915PRIVATE">t</a><a href="?tok=PRIVATE#f">q</a><a href="https://PRIVATE:pw@other.test/p?x=PRIVATE">u</a>
  <form action="/go?tok=PRIVATE"><button formaction="/other?tok=PRIVATE">b</button></form><link rel="canonical" href="https://site.test/?c=PRIVATE">
  <iframe srcdoc="<b title='PRIVATE frame'>PRIVATE frame</b><input value='PRIVATE-frame'>"></iframe><iframe src="https://other.test/pay?tok=PRIVATE"></iframe>
  <div id="host"></div><p id="text">x</p><div id="state" data-state="open" class="card" style="color: red">x</div>
  <script>host.attachShadow({ mode: "open" }).innerHTML = "PRIVATE direct<i title='PRIVATE shadow'>PRIVATE shadow</i><input value='PRIVATE-shadow'><style>b{color:red}</style>"</script>
  <style>p{color:rgb(1, 2, 3)}</style>`;

function changeFields() {
  for (const input of document.querySelectorAll("input")) {
    if (input.type === "checkbox" || input.type === "radio") { input.setAttribute("value", "PRIVATE-late"); input.checked = true; continue; }
    if (/^(text|email|tel|url|search|submit|button|reset)$/.test(input.type)) { input.setAttribute("value", "PRIVATE-late"); input.value = "PRIVATE-later"; }
  }
  document.querySelector("textarea")!.value = "PRIVATE-late-area";
  document.querySelector("select")!.selectedIndex = 0;
  document.getElementById("text")!.firstChild!.nodeValue = "PRIVATE late text";
  for (const name of ["title", "alt", "placeholder", "aria-label", "data-mail"]) document.getElementById("text")!.setAttribute(name, "PRIVATE late " + name);
  document.querySelector("a")!.setAttribute("href", "/late?tok=PRIVATE");
  document.getElementById("host")!.shadowRoot!.firstChild!.nodeValue = "PRIVATE late shadow";
  document.getElementById("host")!.shadowRoot!.append("PRIVATE added shadow");
  document.querySelector("[contenteditable]")!.append("PRIVATE typed");
  const frame = document.querySelector("iframe")!.contentDocument!;
  frame.body.append("PRIVATE frame late");
  frame.querySelector("input")!.setAttribute("value", "PRIVATE-frame-late");
  document.body.insertAdjacentHTML("beforeend", "<b title='PRIVATE added'>PRIVATE added</b><input value='PRIVATE-added'>");
}

test("masking on hides every value, text and spoken label, in the snapshot and in changes", async ({ page }) => {
  const { text } = await recordPage(page, true, allFields, changeFields, typePush);
  expect(text.match(/private.{0,24}/gi)).toBeNull();
  for (const value of [...Object.values(values), "0.4242", "0.5353", "2030-01-02"]) expect(text).not.toContain(`"${value}"`);
  expect(text).not.toContain("tok=");
});

// Every value is one word, as a name can be, so that no rule can tell it from a state by its look.
const oneWord: Array<[string, Record<string, string>]> = [
  ["div", { "data-a": "Anna", "data-b": "anna-smith", "data-pregnant": "yes", "data-age": "42", "data-state": "Anna", "data-theme": "Anna", "data-side": "Anna", "data-size": "Anna",
    "aria-current": "Anna", "aria-expanded": "Anna", "aria-controls": "Anna", role: "Anna", dir: "Anna", lang: "Anna", hidden: "Anna", tabindex: "Anna", contenteditable: "Anna",
    align: "Anna", name: "Anna", for: "Anna", size: "Anna", open: "Anna", href: "Anna", src: "Anna", poster: "Anna", action: "Anna", type: "Anna", rel: "Anna", width: "Anna", media: "Anna",
    rr_secret: "Anna", _cssother: "Anna", "data-rr-is-password": "Anna", target: "Anna", accept: "Anna", autocomplete: "Anna", onclick: "Anna", constructor: "Anna", "accept-charset": "Anna" }],
  ["user-card", { customer: "Anna", secret: "Hunter", age: "42", name: "Anna", for: "Anna", size: "Anna", open: "Anna", checked: "Anna", type: "Anna", href: "Anna", src: "Anna",
    "data-state": "Anna", hidden: "Anna", role: "Anna", "aria-current": "Anna", tabindex: "42" }],
  ["person", { name: "Anna", type: "Anna", href: "Anna" }],
  ["input", { type: "Anna", size: "Anna", maxlength: "Anna", accept: "Anna", list: "Anna", min: "42" }],
  ["a", { name: "Anna", rel: "Anna", type: "Anna", hreflang: "Anna", target: "Anna", download: "Anna" }],
  ["td", { bgcolor: "Anna", width: "Anna", colspan: "Anna", headers: "Anna", abbr: "Anna", scope: "Anna", valign: "Anna" }],
  ["source", { type: "Anna" }], ["style", { type: "Anna", _cssText: "Anna" }],
  ["iframe", { name: "Anna", rr_src: "Anna", allow: "Anna" }], ["video", { rr_mediaState: "Anna", poster: "/p.png", rr_dataURL: "Anna" }], ["dialog", { rr_open_mode: "Anna", rr_width: "Anna", rr_height: "Anna" }],
  ["svg:svg", { customer: "Anna", email: "a@b.c", "data-a": "Anna", "data-state": "Anna", name: "Anna", href: "Anna", xmlns: "Anna", "aria-label": "Anna", _cssText: "Anna" }],
  ["svg:text", { email: "a@b.c", customer: "Anna", age: "42" }], ["svg:person", { d: "Anna", fill: "Anna", href: "Anna" }], ["svg:user-card", { d: "Anna", fill: "Anna" }],
];

function addOneWord({ list, late }: { list: Array<[string, Record<string, string>]>; late: boolean }) {
  const elements = list.map(([tag, attributes], index) => {
    const id = `one-${index}`;
    const element = document.getElementById(id) ?? document.body.appendChild(Object.assign(
      tag.startsWith("svg:") ? document.createElementNS("http://www.w3.org/2000/svg", tag.slice(4)) : document.createElement(tag), { id }));
    return { element, attributes };
  });
  const set = () => {
    for (const { element, attributes } of elements) for (const [name, value] of Object.entries(attributes)) {
      if (/[A-Z]/.test(name)) element.setAttributeNS(null, name, value); // setAttribute would write it in small letters
      else element.setAttribute(name, value);
    }
  };
  if (late) setTimeout(set, 50); // after the elements were recorded without them
  else set();
}

for (const when of ["snapshot", "added", "changed"] as const) {
  test(`masking on hides one-word values of attributes, ${when}`, async ({ page }) => {
    const script = `<script>(${addOneWord.toString()})(${JSON.stringify({ list: oneWord, late: false })})</script>`;
    const { events, text } = await recordPage(page, true, when === "snapshot" ? script : "<p>x</p>", undefined, async (current) => {
      if (when !== "snapshot") await current.evaluate(addOneWord, { list: oneWord, late: when === "changed" });
      await current.waitForTimeout(150);
    });
    const found: string[] = [];
    const look = (value: unknown, path: string) => {
      if (typeof value === "string" && /anna|hunter|smith|a@b\.c|^yes$|^42$/i.test(value)) found.push(`${path}=${value.slice(0, 60)}`);
      else if (value && typeof value === "object") for (const [name, child] of Object.entries(value)) look(child, name);
    };
    look(events, "");
    expect(found).toEqual([]);
    expect(text).toContain('"rr_secret":"****"'); // the elements were recorded at all
    if (when === "changed") expect(events.some((event) => event.data.source === 0 && (event.data.attributes as unknown[]).length > 5)).toBe(true);
  });
}

const signedImages = `<img src="https://anna:pw@other.test/a.png?w=2"><img srcset="https://anna:pw@other.test/b.png 1x, https://anna:pw@other.test/c.png 2x">
  <video poster="https://anna:pw@other.test/d.png"></video><svg><image href="https://anna:pw@other.test/e.png"></image></svg><img id="late"><video id="latevideo"></video>`;

function changeImages() {
  document.getElementById("late")!.setAttribute("src", "https://anna:pw@other.test/f.png");
  document.getElementById("late")!.setAttribute("srcset", "https://anna:pw@other.test/g.png 2x");
  document.getElementById("latevideo")!.setAttribute("poster", "https://anna:pw@other.test/h.png");
}

for (const mask of [false, true]) {
  test(`image addresses have no user name and password, masking ${mask ? "on" : "off"}`, async ({ page }) => {
    const { text } = await recordPage(page, mask, signedImages, changeImages);
    expect(text).not.toContain("anna");
    expect(text).not.toContain("pw@");
    expect(text).toContain("https://other.test/a.png?w=2");
    for (const name of "bcdefgh") expect(text).toContain(`https://other.test/${name}.png`);
  });
}

const looks = `<div data-state="open" data-side="top" data-theme="dark" aria-expanded="true" aria-current="page" role="dialog" dir="rtl" lang="pt-BR" tabindex="-1">x</div>
  <x-tabs id="tabs" class="wide" role="tablist" hidden></x-tabs><table><td width="50%" colspan="2" bgcolor="#ff0000">x</td></table>
  <svg viewBox="0 0 10 10" width="10"><path d="M0 0h10" fill="red" stroke-width="2" transform="scale(2)"></path><g data-state="closed"></g></svg>
  <input name="given-name" type="checkbox" checked><ol start="3" type="a"><li>x</ol><dialog open>x</dialog><link rel="stylesheet" href="https://other.test/look.css?v=2" media="screen">`;

test("masking on keeps the states and the drawing", async ({ page }) => {
  const { text } = await recordPage(page, true, looks);
  for (const part of ['"data-state":"open"', '"data-side":"top"', '"data-theme":"dark"', '"aria-expanded":"true"', '"aria-current":"page"', '"role":"dialog"', '"dir":"rtl"', '"lang":"pt-BR"',
    '"tabindex":"-1"', '"class":"wide"', '"role":"tablist"', '"width":"50%"', '"colspan":"2"', '"bgcolor":"#ff0000"', '"viewBox":"0 0 10 10"', '"d":"M0 0h10"', '"fill":"red"', '"stroke-width":"2"',
    '"transform":"scale(2)"', '"data-state":"closed"', '"name":"given-name"', '"start":"3"', '"rr_open_mode":"non-modal"', '"href":"https://other.test/look.css?v=2"', '"media":"screen"']) expect(text).toContain(part);
});

test("masking on keeps what the page needs to look right", async ({ page }) => {
  const { text } = await recordPage(page, true, allFields);
  expect(text).toContain('"src":"https://site.test/photo.png?size=2"');
  expect(text).toContain('"data-state":"open"');
  expect(text).toContain('"class":"card"');
  expect(text).toContain("rgb(1, 2, 3)");
  expect(text).toContain('"href":"mailto:"');
  expect(text).toContain('"type":"checkbox"');
});

test("masking off keeps ordinary fields and texts", async ({ page }) => {
  const { text } = await recordPage(page, false, allFields, changeFields);
  for (const value of ["PRIVATE-email", "PRIVATE-area", "PRIVATE title", "PRIVATE placeholder", "PRIVATE text", "PRIVATE-later", "PRIVATE late text", "918273"]) expect(text).toContain(value);
});
