import { useLayoutEffect, useRef, type ReactNode } from 'react'

import { BrandLogo } from '@/components/BrandLogo'
import { PoweredBySupermetry } from '@/components/PoweredBySupermetry'
import { SupportLink } from '@/components/SupportLink'
import { Card, CardContent, CardDescription, CardHeader } from '@/components/ui/card'

export function AuthScreen({ title, description, children, keepPlace = false }: {
  title: string; description: string; children: ReactNode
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
    <main className="dark relative isolate grid min-h-dvh place-items-center overflow-hidden bg-background px-5 py-12 text-foreground">
      <section ref={section} className="flex w-full max-w-sm flex-col items-center gap-6">
        <BrandLogo className="h-8 w-auto" />
        <Card className="w-full">
          <CardHeader className="px-6">
            <h1 className="text-xl font-semibold tracking-tight">{title}</h1>
            <CardDescription>{description}</CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-4 px-6">{children}</CardContent>
        </Card>
        <SupportLink className="text-xs" />
        <PoweredBySupermetry className="text-xs text-muted-foreground hover:text-foreground" />
      </section>
    </main>
  )
}
