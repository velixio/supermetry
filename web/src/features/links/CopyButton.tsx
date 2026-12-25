import { useEffect, useRef, useState } from 'react'
import { CheckIcon, CopyIcon } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { copyText } from '@/lib/clipboard'
import { dismissCopyMessage, showTextToCopy } from '@/lib/copyWithToast'
import { en } from '@/messages/en'
import { mainLinks } from '@/messages/mainLinks'

/** Copies text and says whether it worked. The text is not always on the page, so a message shows it on failure. */
export function CopyButton({ text, label, children }: { text: string; label: string; children?: string }) {
  const [copied, setCopied] = useState(false)
  const timer = useRef<number | undefined>(undefined)
  useEffect(() => () => window.clearTimeout(timer.current), [])
  async function copy() {
    window.clearTimeout(timer.current)
    const ok = await copyText(text)
    setCopied(ok)
    if (!ok) return showTextToCopy(text, label)
    dismissCopyMessage()
    timer.current = window.setTimeout(() => setCopied(false), 4000)
  }
  return (
    <>
      <Button aria-label={label} className="max-sm:min-h-11" type="button" variant="outline" onClick={() => void copy()}>
        {copied ? <CheckIcon data-icon="inline-start" /> : <CopyIcon data-icon="inline-start" />}
        {children ?? (copied ? en.linksUi.copied : mainLinks.copy)}
      </Button>
      <span className="sr-only" role="status">{copied ? en.linksUi.copied : ''}</span>
    </>
  )
}
