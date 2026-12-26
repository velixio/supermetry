/** A message with parts between backticks, each shown as code. The marks stay in every translation. */
export function InlineCode({ text }: { text: string }) {
  return text.split('`').map((part, index) => index % 2 === 1 ? <code key={index} dir="ltr">{part}</code> : part)
}
