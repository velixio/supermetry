// copyText copies text to the clipboard. The async Clipboard API only exists in
// secure contexts (HTTPS or localhost), so plain-http instances fall back to a
// hidden textarea + execCommand. Returns false when both fail so the caller
// can ask the user to copy manually.
export async function copyText(text: string): Promise<boolean> {
  if (typeof navigator !== "undefined" && navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      // fall through to the legacy path
    }
  }
  const focused = document.activeElement;
  const area = document.createElement("textarea");
  area.value = text;
  area.setAttribute("readonly", "");
  area.style.position = "fixed";
  area.style.opacity = "0";
  document.body.appendChild(area);
  area.select();
  try {
    return document.execCommand("copy");
  } catch {
    return false;
  } finally {
    document.body.removeChild(area);
    // Selecting the textarea took the focus; keyboard users need it back.
    if (focused instanceof HTMLElement) focused.focus({ preventScroll: true });
  }
}
