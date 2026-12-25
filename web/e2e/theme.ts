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
  // A finished one does not count: Chromium can keep it in the list for as long as a closed <details> hides its element.
  // The poll returns the transitions that still run, so that a failure names them.
  // Not waitForFunction: it takes the promise of an async function for true.
  await expect.poll(() => page.evaluate(async () => {
    for (let frame = 0; frame < 3; frame++) {
      await new Promise((resolve) => requestAnimationFrame(resolve))
      const running = document.getAnimations().filter((animation) => animation instanceof CSSTransition && animation.playState !== 'finished') as CSSTransition[]
      if (running.length > 0) return running.slice(0, 5).map((transition) => {
        const target = (transition.effect as KeyframeEffect).target
        const name = target ? `${target.tagName.toLowerCase()}.${target.getAttribute('class') ?? ''}` : 'no element'
        return `${transition.transitionProperty} of <${name}>: ${transition.playState}, pending ${transition.pending}, at ${transition.currentTime} ms (${running.length} in all)`
      })
    }
    return []
  }), { message: 'transitions that still run after the theme switch' }).toEqual([])
}
