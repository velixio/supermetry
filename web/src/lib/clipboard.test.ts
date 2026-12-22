import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { copyText } from "./clipboard";

describe("copyText", () => {
  it("uses the Clipboard API when available", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
    expect(await copyText("hello")).toBe(true);
    expect(writeText).toHaveBeenCalledWith("hello");
  });
});

describe("copyText on plain http (no Clipboard API)", () => {
  let clipboard = "";
  const setExec = (exec: () => boolean) =>
    Object.defineProperty(document, "execCommand", { configurable: true, value: exec });

  // Like Chromium: the copy event goes to the focused element, an unhandled event copies the
  // selected text, and the command reports success even when that selection is empty.
  const browserCopy = () => {
    const target = document.activeElement ?? document.body;
    const data = new Map<string, string>();
    const event = Object.assign(new Event("copy", { bubbles: true, cancelable: true }), {
      clipboardData: { setData: (type: string, value: string) => data.set(type, value) },
    });
    if (!target.dispatchEvent(event)) clipboard = data.get("text/plain") ?? "";
    else if (target instanceof HTMLTextAreaElement) clipboard = target.value;
    return true;
  };

  beforeEach(() => {
    clipboard = "old content";
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: undefined });
    setExec(browserCopy);
    // Browsers focus a textarea on select(); jsdom does not.
    vi.spyOn(HTMLTextAreaElement.prototype, "select").mockImplementation(function (this: HTMLTextAreaElement) { this.focus(); });
  });
  afterEach(() => {
    document.body.replaceChildren();
    vi.restoreAllMocks();
  });

  it("copies several lines unchanged and leaves nothing behind", async () => {
    expect(await copyText("one\n  two\n")).toBe(true);
    expect(clipboard).toBe("one\n  two\n");
    expect(document.body.childNodes).toHaveLength(0);
    clipboard = "";
    browserCopy();
    expect(clipboard).toBe("");
  });

  it("copies while a dialog keeps the focus inside itself", async () => {
    const button = document.body.appendChild(document.createElement("button"));
    button.focus();
    const trap = (event: FocusEvent) => { if (event.target !== button) button.focus(); };
    document.addEventListener("focusin", trap);
    try {
      expect(await copyText("secret key")).toBe(true);
      expect(clipboard).toBe("secret key");
      expect(document.activeElement).toBe(button);
    } finally {
      document.removeEventListener("focusin", trap);
    }
  });

  it("gives the focus back if the browser moved it", async () => {
    const button = document.body.appendChild(document.createElement("button"));
    const other = document.body.appendChild(document.createElement("button"));
    button.focus();
    setExec(() => { other.focus(); return browserCopy(); });
    expect(await copyText("x")).toBe(true);
    expect(document.activeElement).toBe(button);
  });

  it("reports failure when the browser claims success without a copy event", async () => {
    setExec(() => true);
    expect(await copyText("x")).toBe(false);
  });

  it("reports failure when the browser refuses", async () => {
    setExec(() => false);
    expect(await copyText("x")).toBe(false);
  });
});
