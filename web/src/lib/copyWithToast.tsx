import { toast } from 'sonner'

import { copyText } from '@/lib/clipboard'
import { en } from '@/messages/en'

/**
 * Copies from a menu, which closes at once and has no place for an answer. When the browser refuses, the message
 * holds the text and stays until it is closed, because the menu does not show the text anywhere.
 */
export async function copyWithToast(text: string, label: string): Promise<void> {
  if (await copyText(text)) {
    toast.success(en.linksUi.copied)
    return
  }
  toast.error(en.linksUi.copyManual, {
    description: (
      <textarea
        readOnly
        rows={3}
        aria-label={label}
        value={text}
        dir="ltr"
        className="mt-1 w-full resize-none rounded-md bg-muted p-2 font-mono text-xs text-foreground"
        onFocus={(event) => event.currentTarget.select()}
        // Dragging would move the message instead of selecting the text.
        onPointerDown={(event) => event.stopPropagation()}
      />
    ),
    classNames: { content: 'min-w-0 flex-1' },
    duration: Infinity,
    action: { label: en.common.close, onClick: () => {} },
  })
}
