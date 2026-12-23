import { toast } from 'sonner'

import { copyText } from '@/lib/clipboard'
import { en } from '@/messages/en'

// One message at a time: the next copy removes it. Each has an id of its own: a used one is not announced again, and
// shows nothing while the old message is still leaving.
let shown: string | number | undefined

/** Removes the message of the last copy. After a failure it holds the text, which may be a link that gives access. */
export function dismissCopyMessage(): void {
  if (shown !== undefined) toast.dismiss(shown)
  shown = undefined
}

/** Copies where the page has no place for an answer, such as from a menu, which closes at once. */
export async function copyWithToast(text: string, label: string): Promise<void> {
  if (await copyText(text)) {
    dismissCopyMessage()
    shown = toast.success(en.linksUi.copied)
    return
  }
  showTextToCopy(text, label)
}

/** For a browser that refuses to copy: a message that holds the text, and stays until it is closed. */
export function showTextToCopy(text: string, label: string): void {
  dismissCopyMessage()
  shown = toast.error(en.linksUi.copyManual, {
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
