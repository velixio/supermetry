import { expect, type Page } from '@playwright/test'

/**
 * Sets the theme through the app's `D` shortcut (the toggle itself now lives in the account menu,
 * which is inside the drawer on phones). Does nothing when the theme already matches.
 */
export async function setTheme(page: Page, theme: 'light' | 'dark') {
  const isDark = () => page.evaluate(() => document.documentElement.classList.contains('dark'))
  if ((await isDark()) !== (theme === 'dark')) {
    await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur())
    await page.keyboard.press('d')
  }
  await expect.poll(isDark).toBe(theme === 'dark')
  // Colors change over a few frames, also with reduced motion: a color inherited from an element
  // that changes starts its own change after it. Wait for three frames in which none is running.
  // Not waitForFunction: it takes the promise of an async function for true.
  await expect.poll(() => page.evaluate(async () => {
    for (let frame = 0; frame < 3; frame++) {
      await new Promise((resolve) => requestAnimationFrame(resolve))
      if (document.getAnimations().some((animation) => animation instanceof CSSTransition)) return false
    }
    return true
  })).toBe(true)
}
