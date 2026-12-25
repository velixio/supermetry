import { record, type eventWithTime } from "rrweb";

// What a recording may hold. rrweb has a hook for the values of fields and for texts, but none for the other
// attributes, for texts right inside a shadow root, or for a value attribute that the field no longer shows.
// So every event goes through here once more before it is kept.

type Attributes = Record<string, unknown>;
type SerializedNode = {
  type: number;
  id: number;
  tagName?: string;
  isSVG?: boolean;
  attributes?: Attributes;
  textContent?: string;
  childNodes?: SerializedNode[];
};
type Mutation = {
  texts: Array<{ id: number; value: string | null }>;
  attributes: Array<{ id: number; attributes: Attributes }>;
  adds: Array<{ parentId: number; node: SerializedNode }>;
};

const ELEMENT = 2;
const COMMENT = 5;

// With masking on, only what these lists name stays readable; every other attribute becomes stars. Never add a
// rule that looks at the text and guesses: a short word can be a name.
const words = (text: string) => new Set(text.split(" "));

/** Kept on every element, custom ones too. The page says that names in them can be read. */
const free = words("id class style part slot");

/** Kept on every element, but only with one of these values. */
const known: Record<string, Set<string>> = {};
const keep = (names: string, values: string) => { for (const name of names.split(" ")) known[name] = words(values); };
const yesNo = "true false";
keep("dir", "ltr rtl auto");
keep("hidden", "hidden until-found true false");
keep("role", "alert alertdialog application article banner blockquote button caption cell checkbox code columnheader combobox " +
  "complementary contentinfo definition deletion dialog directory document emphasis feed figure form generic grid gridcell group " +
  "heading img image insertion link list listbox listitem log main mark marquee math menu menubar menuitem menuitemcheckbox " +
  "menuitemradio meter navigation none note option paragraph presentation progressbar radio radiogroup region row rowgroup rowheader " +
  "scrollbar search searchbox separator slider spinbutton status strong subscript superscript switch tab table tablist tabpanel term " +
  "textbox time timer toolbar tooltip tree treegrid treeitem");
/** Kept on every element whose name has no hyphen. */
keep("inert disabled checked multiple readonly required open nowrap reversed controls loop muted playsinline autofocus", yesNo);
keep("contenteditable", yesNo + " plaintext-only");
keep("draggable spellcheck", yesNo);
keep("translate", "yes no");
keep("popover", "auto manual hint");
keep("align", "left right center justify start end top middle bottom");
keep("valign", "top middle bottom baseline");
keep("scope", "row col rowgroup colgroup");
keep("aria-expanded aria-selected aria-hidden aria-disabled aria-busy aria-modal aria-required aria-readonly aria-multiselectable " +
  "aria-multiline aria-atomic data-disabled data-highlighted data-selected data-active data-checked data-open data-closed data-focus " +
  "data-hover data-focus-visible data-pressed data-loading", yesNo);
keep("aria-checked aria-pressed", yesNo + " mixed");
keep("aria-current", yesNo + " page step location date time");
keep("aria-invalid", yesNo + " grammar spelling");
keep("aria-haspopup", yesNo + " menu listbox tree grid dialog");
keep("aria-live", "off polite assertive");
keep("aria-sort", "ascending descending none other");
keep("aria-orientation data-orientation", "horizontal vertical");
keep("data-state", "open closed on off checked unchecked indeterminate active inactive visible hidden delayed-open instant-open " +
  "expanded collapsed selected loading loaded complete idle error");
keep("data-side", "top right bottom left");
keep("data-align", "start center end");
keep("data-placement data-popper-placement", "top right bottom left top-start top-end right-start right-end bottom-start bottom-end left-start left-end");
keep("data-motion", "from-start from-end to-start to-end");
keep("data-theme data-mode data-color-scheme data-color-mode data-bs-theme", "light dark auto system");
keep("data-size", "xs sm md lg xl default icon");
keep("data-variant", "default primary secondary destructive outline ghost link success warning danger info");

/** Kept only on the elements for which HTML defines them; a second list holds the values that may stay. */
const own: Record<string, [Set<string>, Set<string>?]> = {
  name: [words("input select textarea button slot meta")],
  for: [words("label output")],
  type: [words("input button ol ul li style"), words("text email tel url search number date datetime-local month week time color range " +
    "checkbox radio submit button reset image file password hidden 1 a A i I disc circle square text/css")],
  rel: [words("link a area")], // see linkTypes
  media: [words("link style source")],
  sizes: [words("img source link")],
  imagesizes: [words("link")],
  wrap: [words("textarea"), words("soft hard off")],
  crossorigin: [words("img video audio link"), words("anonymous use-credentials")],
  display: [words("math"), words("block inline")],
};
const linkTypes = words("stylesheet alternate icon shortcut apple-touch-icon preload prefetch modulepreload preconnect dns-prefetch " +
  "canonical manifest nofollow noopener noreferrer external");

/** The same, for a number with an optional % or px. */
const numbers: Record<string, Set<string>> = {
  width: words("img video canvas iframe embed object table td th col colgroup input source hr pre"),
  height: words("img video canvas iframe embed object table td th tr input source"),
  size: words("input select font hr"),
  cols: words("textarea"), rows: words("textarea"),
  colspan: words("td th"), rowspan: words("td th"), span: words("col colgroup"),
  start: words("ol"),
  border: words("table img"), cellpadding: words("table"), cellspacing: words("table"),
  maxlength: words("input textarea"), minlength: words("input textarea"),
};
const colors: Record<string, Set<string>> = {
  bgcolor: words("body table tr td th"), color: words("font basefont hr"),
};

/** What the drawing elements of SVG need, on these elements only. */
const drawing = words("accumulate additive alignment-baseline amplitude attributename attributetype azimuth basefrequency baseline-shift begin " +
  "bias by calcmode clip clip-path clip-rule clippathunits color color-interpolation color-interpolation-filters cursor cx cy d " +
  "diffuseconstant direction display divisor dominant-baseline dur dx dy edgemode elevation end exponent fill fill-opacity fill-rule " +
  "filter filterunits flood-color flood-opacity font-family font-size font-size-adjust font-stretch font-style font-variant font-weight " +
  "fr from fx fy gradienttransform gradientunits height image-rendering in in2 intercept k1 k2 k3 k4 kernelmatrix kernelunitlength " +
  "keypoints keysplines keytimes lengthadjust letter-spacing lighting-color limitingconeangle marker-end marker-mid marker-start " +
  "markerheight markerunits markerwidth mask maskcontentunits maskunits max method min mode numoctaves offset opacity operator order " +
  "orient overflow paint-order path pathlength patterncontentunits patterntransform patternunits pointer-events points pointsatx pointsaty " +
  "pointsatz preservealpha preserveaspectratio primitiveunits r radius refx refy repeatcount repeatdur restart result rotate rx ry scale " +
  "seed shape-rendering slope spacing specularconstant specularexponent spreadmethod startoffset stddeviation stitchtiles stop-color " +
  "stop-opacity stroke stroke-dasharray stroke-dashoffset stroke-linecap stroke-linejoin stroke-miterlimit stroke-opacity stroke-width " +
  "surfacescale tablevalues targetx targety text-anchor text-decoration text-rendering textlength to transform transform-origin type " +
  "unicode-bidi values vector-effect version viewbox visibility width word-spacing writing-mode x x1 x2 xchannelselector y y1 y2 " +
  "ychannelselector z zoomandpan");
const drawings = words("svg g defs symbol use image path rect circle ellipse line polyline polygon text tspan textpath marker pattern mask " +
  "clippath lineargradient radialgradient stop filter feblend fecolormatrix fecomponenttransfer fecomposite feconvolvematrix " +
  "fediffuselighting fedisplacementmap fedistantlight fedropshadow feflood fefunca fefuncb fefuncg fefuncr fegaussianblur feimage femerge " +
  "femergenode femorphology feoffset fepointlight fespecularlighting fespotlight fetile feturbulence foreignobject switch view a style " +
  "animate animatemotion animatetransform mpath set");

/** Addresses of pages, by element: playback does not load them. */
const links: Record<string, Set<string>> = {
  href: words("a area link base"), action: words("form"), formaction: words("button input"), data: words("object"),
  src: words("iframe frame embed script"),
};
/** Addresses of images and media, by element: playback shows what they name. */
const pictures: Record<string, Set<string>> = {
  src: words("img source video audio track input"), srcset: words("img source"), imagesrcset: words("link"), poster: words("video"),
  background: words("body table td th"),
};
const pictured = words("use image feimage lineargradient radialgradient pattern textpath filter mpath");

const listed = (lists: object, name: string) => Object.prototype.hasOwnProperty.call(lists, name);
const has = (lists: Record<string, Set<string>>, name: string, tag: string) => listed(lists, name) && lists[name].has(tag);

const stars = (text: string) => "*".repeat(text.length);
const hideText = (text: string) => text.replace(/\S/g, "*");

/** An address without its query string, its fragment and a user name. */
export function plainAddress(address: string): string {
  return address.replace(/[?#][^]*$/, "").replace(/^([a-z][\w+.-]*:)?\/\/[^/]*@/i, "$1//");
}

/** Of mailto:, tel:, data: and the like only the kind stays: the rest is the content. */
function linkAddress(address: string): string {
  const kind = /^\s*([a-z][\w+.-]*:)/i.exec(address)?.[1];
  return kind && !/^(https?|file):$/i.test(kind) ? kind : plainAddress(address);
}

/** The address of an image without a user name and password; it needs the rest. */
function imageAddress(address: string): string {
  return address.replace(/(^|[\s,])([a-z][\w+.-]*:)?[\\/]{2,}[^\\/?#\s]*@/gi, "$1$2//");
}

// A password field that was switched to text, as "show password" does, stays a secret.
const secrets = new WeakSet<Element>();

function isSecret(element: Element | null, attributes: Attributes = {}): boolean {
  const read = (name: string) => String(attributes[name] ?? element?.getAttribute(name) ?? "").toLowerCase();
  const types = [read("type"), String((element as HTMLInputElement | null)?.type ?? "").toLowerCase()];
  const secret = types.includes("password") || types.includes("hidden") ||
    read("autocomplete").split(/\s+/).some((token) => /^cc-|^(current|new)-password$|^one-time-code$/.test(token)) ||
    Boolean(element && (secrets.has(element) || element.hasAttribute("data-rr-is-password")));
  if (secret && element) secrets.add(element);
  return secret;
}

/** Password, hidden and card fields: masked whatever the setting. */
export function isSecretField(element: Element | null, attributes?: Attributes): boolean {
  const tag = element?.tagName.toUpperCase() ?? "";
  return /^(INPUT|TEXTAREA|SELECT)$/.test(tag) && isSecret(element, attributes);
}

function nodeOf(id: number): Node | null {
  return record.mirror.getNode(id);
}

function elementOf(id: number): Element | null {
  const node = nodeOf(id);
  return node?.nodeType === Node.ELEMENT_NODE ? node as Element : null;
}

/** What rrweb itself adds to an element. A page can write an attribute of the same name: that one is masked. */
function rrwebAttribute(tag: string, name: string, value: string, element: Element | null): string | undefined {
  if (name === "data-rr-is-password") return value === "true" ? value : undefined;
  if (!element || [...element.attributes].some((attribute) => attribute.name === name)) return undefined;
  if (name === "_cssText") return tag === "style" || tag === "link" ? value : undefined;
  if (name === "rr_src") return tag === "iframe" ? linkAddress(value) : undefined;
  if (name === "rr_width" || name === "rr_height") return /^[\d.]+px$/.test(value) ? value : undefined;
  if (name === "rr_mediaState") return /^(paused|played)$/.test(value) ? value : undefined;
  if (name === "rr_open_mode") return /^(non-)?modal$/.test(value) ? value : undefined;
  return undefined;
}

/** Whether masking leaves this attribute as it is. */
function stays(tag: string, svg: boolean, name: string, value: string, read: (name: string) => string): boolean {
  if (free.has(name)) return true;
  if (name === "lang" || name === "xml:lang") return /^[a-z]{2,3}(-[a-z]{4})?(-([a-z]{2}|\d{3}))?$/i.test(value);
  const custom = tag.includes("-");
  if (listed(known, name) && (!custom || /^(dir|hidden|role)$/.test(name))) return value === name || known[name].has(value.toLowerCase());
  if (custom) return false;
  if (name === "tabindex") return /^-?\d{1,5}$/.test(value);
  if (svg) return drawings.has(tag) && drawing.has(name) || /^xmlns(:xlink)?$/.test(name) && /^http:\/\/www\.w3\.org\/(2000\/svg|1999\/xlink)$/.test(value);
  if (name === "rel") return own.rel[0].has(tag) && value.toLowerCase().split(/\s+/).every((type) => linkTypes.has(type));
  if (listed(own, name) && own[name][0].has(tag)) return own[name][1]?.has(value) ?? true;
  if (name === "type" && tag === "source") return /^(audio|video|image)\/[\w.+-]+(;.*)?$/i.test(value);
  if (has(numbers, name, tag)) return /^-?\d+(\.\d+)?(%|px)?$/.test(value);
  return name === "content" && tag === "meta" && /^(viewport|color-scheme)$/i.test(read("name"));
}

function maskAttribute(tag: string, svg: boolean, name: string, value: string, element: Element | null, read: (name: string) => string): string | undefined {
  const lower = name.toLowerCase();
  if (name.startsWith("rr_") || name === "_cssText" || name === "data-rr-is-password") return rrwebAttribute(tag, name, value, element) ?? hideText(value);
  if (lower === "value") return tag === "progress" || tag === "meter" || tag === "li" ? undefined : stars(value);
  if (svg && (lower === "href" || lower === "xlink:href")) return tag === "a" ? linkAddress(value) : pictured.has(tag) ? value : hideText(value);
  if (!svg && tag === "link" && lower === "href" && /\bstylesheet\b/i.test(read("rel"))) return imageAddress(value);
  if (!svg && has(links, lower, tag)) return linkAddress(value);
  if (!svg && has(pictures, lower, tag)) return value;
  // Without the attribute, not with stars: a browser reads a color into any text.
  if (!svg && has(colors, lower, tag)) return /^#?[\da-f]{6}$/i.test(value) || CSS.supports("color", value) ? value : undefined;
  return stays(tag, svg, lower, value, read) ? value : hideText(value);
}

function maskAttributes(id: number, attributes: Attributes, mask: boolean, tagName?: string, isSVG?: boolean): void {
  const element = elementOf(id);
  const tag = (tagName ?? element?.tagName ?? "").toLowerCase();
  const svg = isSVG ?? element?.namespaceURI === "http://www.w3.org/2000/svg";
  // The document in srcdoc is recorded as nodes; the attribute would hold it a second time, unmasked.
  delete attributes.srcdoc;
  const field = tag === "input" || tag === "textarea" || tag === "select";
  const secret = field && isSecret(element, attributes);
  if (tag === "option" && (mask || isSecretField(element?.closest("select") ?? null))) delete attributes.selected;
  if (secret && typeof attributes.value === "string") attributes.value = stars(attributes.value);
  for (const [name, value] of Object.entries(attributes)) {
    const lower = name.toLowerCase();
    if (typeof value === "string" && (svg ? /^(xlink:)?href$/.test(lower) && pictured.has(tag) : has(pictures, lower, tag))) attributes[name] = imageAddress(value);
  }
  if (!mask) return;
  const all = { ...attributes }; // the loop replaces them one by one
  const read = (name: string) => String(all[name] ?? element?.getAttribute(name) ?? "");
  for (const [name, value] of Object.entries(attributes)) {
    if (typeof value === "number" && name === "value") delete attributes.value;
    if (typeof value !== "string") continue;
    const masked = maskAttribute(tag, svg, name, value, element, read);
    if (masked === undefined) delete attributes[name];
    else attributes[name] = masked;
  }
}

function maskTree(root: SerializedNode, parent: Element | null, mask: boolean): void {
  const nodes: Array<{ node: SerializedNode; style: boolean; secret: boolean }> =
    [{ node: root, style: parent?.tagName.toUpperCase() === "STYLE", secret: isSecretField(parent) }];
  while (nodes.length) {
    const { node, style, secret } = nodes.pop()!;
    if (typeof node.textContent === "string" && !style) {
      if (node.type === COMMENT) node.textContent = mask ? "" : node.textContent;
      else if (mask || secret) node.textContent = hideText(node.textContent);
    }
    const inSecret = node.type === ELEMENT && node.tagName === "textarea" && isSecretField(elementOf(node.id), node.attributes);
    if (node.type === ELEMENT && node.attributes) maskAttributes(node.id, node.attributes, mask, node.tagName, node.isSVG);
    const inStyle = node.type === ELEMENT && node.tagName === "style";
    for (const child of node.childNodes ?? []) nodes.push({ node: child, style: inStyle, secret: inSecret });
  }
}

/** Changes the event in place. Call it at once: it looks at the elements as they are now. */
export function maskEvent(event: eventWithTime, mask: boolean): void {
  const data = event.data as Record<string, unknown>;
  if (event.type === 4) data.href = plainAddress(String(data.href));
  if (event.type === 2) maskTree(data.node as SerializedNode, null, mask);
  if (event.type !== 3) return;
  if (data.source === 0) {
    const mutation = event.data as unknown as Mutation;
    for (const add of mutation.adds) maskTree(add.node, elementOf(add.parentId), mask);
    for (const change of mutation.attributes) maskAttributes(change.id, change.attributes, mask);
    for (const text of mutation.texts) {
      if (typeof text.value !== "string") continue;
      const node = nodeOf(text.id);
      const parent = node?.parentElement ?? null;
      if (parent?.tagName.toUpperCase() === "STYLE") continue;
      if (node?.nodeType === Node.COMMENT_NODE) text.value = mask ? "" : text.value;
      else if (mask || isSecretField(parent)) text.value = hideText(text.value);
    }
  }
  if (data.source === 5 && typeof data.text === "string" && (mask || isSecretField(elementOf(data.id as number)))) data.text = stars(data.text);
}
