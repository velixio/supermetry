import { useLayoutEffect, useRef, type ReactNode } from 'react'

import type { Theme } from '@/lib/theme'
import { BrandLogo } from '@/components/BrandLogo'
import { PoweredBySupermetry } from '@/components/PoweredBySupermetry'
import { SupportLink } from '@/components/SupportLink'
import { Card, CardContent, CardDescription, CardHeader } from '@/components/ui/card'

export function AuthScreen({ title, description, tagline, theme = 'dark', children, keepPlace = false }: {
  title: string; description?: string; tagline?: string; theme?: Theme; children: ReactNode
  /** The page grows only downwards from where it first appears, although it is centered. */
  keepPlace?: boolean
}) {
  const section = useRef<HTMLElement>(null)
  useLayoutEffect(() => {
    const element = section.current
    if (!keepPlace || !element?.parentElement) return
    const parent = element.parentElement
    let width = window.innerWidth
    const place = () => {
      element.style.alignSelf = element.style.marginTop = ''
      const top = element.offsetTop - parseFloat(getComputedStyle(parent).paddingTop || '0')
      element.style.alignSelf = 'start'
      element.style.marginTop = `${Math.max(0, top)}px`
    }
    // Turning a phone leaves less height, or more. Its keyboard changes only the height, and must not move the form.
    const turned = () => {
      if (window.innerWidth === width) return
      width = window.innerWidth
      place()
    }
    place()
    window.addEventListener('resize', turned)
    return () => window.removeEventListener('resize', turned)
  }, [keepPlace])
  return (
    <main className={`${theme === 'dark' ? 'dark' : ''} relative isolate grid min-h-dvh place-items-center overflow-hidden bg-background px-5 py-12 text-foreground`}>
      <section ref={section} className="flex w-full min-w-0 max-w-sm flex-col items-center gap-6">
        {tagline ? <header className="flex flex-col items-center gap-2 text-center">
          <BrandLogo className="h-10 w-auto" />
          <p className="text-sm text-balance text-muted-foreground">{tagline}</p>
        </header> : <BrandLogo className="h-8 w-auto" />}
        <Card className={tagline ? 'w-full gap-6 py-6 sm:py-8' : 'w-full'}>
          <CardHeader className="px-6">
            <h1 className="text-xl font-semibold tracking-tight">{title}</h1>
            {description ? <CardDescription>{description}</CardDescription> : null}
          </CardHeader>
          <CardContent className="flex flex-col gap-4 px-6">{children}</CardContent>
        </Card>
        <SupportLink className="text-xs" />
        <PoweredBySupermetry className="text-xs text-muted-foreground hover:text-foreground" />
      </section>
    </main>
  )
}
