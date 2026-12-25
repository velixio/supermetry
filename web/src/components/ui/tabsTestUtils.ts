/** The tabs on the page whose aria-controls names an element that does not exist. */
export function tabsWithoutTheirPanel(): string[] {
  return [...document.querySelectorAll('[role=tab][aria-controls]')]
    .filter((tab) => !document.getElementById(tab.getAttribute('aria-controls')!))
    .map((tab) => tab.textContent ?? '')
}
