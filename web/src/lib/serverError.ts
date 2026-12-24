import { fmt } from '@/lib/format'
import { serverErrors, type ServerErrorParams } from '@/messages/serverErrors'

/**
 * The text for an error of the server in the user's language, by its code. Without a code that
 * the dashboard knows, the English detail of the server stays.
 */
export function serverErrorText(body: unknown): string | undefined {
  if (!body || typeof body !== 'object') return undefined
  const { code, params } = body as { code?: unknown; params?: ServerErrorParams }
  if (typeof code !== 'string' || !Object.hasOwn(serverErrors, code)) return undefined
  const text = serverErrors[code as keyof typeof serverErrors]
  if (typeof text === 'string') return text
  if (!params) return undefined
  return text(params.date ? { ...params, date: fmt.date(params.date, 'UTC') } : params)
}
