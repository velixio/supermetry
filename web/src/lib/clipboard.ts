// copyText copies text to the clipboard. The async Clipboard API only exists in
// secure contexts (HTTPS or localhost), so plain-http instances fall back to
// execCommand. Returns false when both fail so the caller can ask the user to
// copy manually.
export async function copyText(text: string): Promise<boolean> {
  if (typeof navigator !== "undefined" && navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      // fall through to the legacy path
    }
  }
  return legacyCopy(text);
}

// execCommand("copy") copies the selection and returns true even when nothing is
// selected. Focusing a hidden textarea is not enough: open dialogs and menus take
// the focus back at once and the selection goes with it. So this answers the copy
// event with the text itself, and only a handled event counts as a copy.
function legacyCopy(text: string): boolean {
  let copied = false;
  const onCopy = (event: ClipboardEvent) => {
    if (!event.clipboardData) return;
    event.clipboardData.setData("text/plain", text);
    event.preventDefault();
    event.stopImmediatePropagation();
    copied = true;
  };
  const focused = document.activeElement;
  // Some browsers send no copy event without a selection. Selecting a span, unlike
  // a textarea, does not move the focus.
  const span = document.createElement("span");
  span.textContent = text;
  span.setAttribute("aria-hidden", "true");
  span.style.cssText = "position:fixed;top:0;opacity:0;white-space:pre;-webkit-user-select:text;user-select:text";
  document.body.appendChild(span);
  const selection = document.getSelection();
  selection?.selectAllChildren(span);
  window.addEventListener("copy", onCopy, true);
  try {
    return document.execCommand("copy") && copied;
  } catch {
    return false;
  } finally {
    window.removeEventListener("copy", onCopy, true);
    selection?.removeAllRanges();
    span.remove();
    // Keyboard users need the focus where it was, even if a browser moved it.
    if (focused instanceof HTMLElement) focused.focus({ preventScroll: true });
  }
}
