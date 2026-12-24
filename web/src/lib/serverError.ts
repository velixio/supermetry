import { fmt } from '@/lib/format'
import { serverErrors, type ServerErrorParams } from '@/messages/serverErrors'

const forms: Record<string, (value: string) => string | undefined> = {
  count: (value) => (/^\d{1,9}$/.test(value) ? value : undefined),
  date: (value) => {
    const day = new Date(`${value}T12:00:00Z`)
    // A day such as February 30 can become another one.
    return !Number.isNaN(day.getTime()) && day.toISOString().slice(0, 10) === value ? fmt.date(value, 'UTC') : undefined
  },
}

/** The values as the texts show them. Using one that is missing or impossible throws. */
function shown(params: unknown): ServerErrorParams {
  return new Proxy({}, {
    get(_, name) {
      const value = params && typeof params === 'object' ? (params as Record<PropertyKey, unknown>)[name] : undefined
      const text = typeof value === 'string' ? forms[String(name)]?.(value) : undefined
      if (text === undefined) throw new RangeError('a value of a server error is missing or impossible')
      return text
    },
  })
}

/**
 * The text for an error of the server in the user's language, by its code. Without a code that
 * the dashboard knows, or with a wrong value, the English detail of the server stays.
 */
export function serverErrorText(body: unknown): string | undefined {
  if (!body || typeof body !== 'object') return undefined
  const { code, params } = body as { code?: unknown; params?: unknown }
  if (typeof code !== 'string' || !Object.hasOwn(serverErrors, code)) return undefined
  const text = serverErrors[code as keyof typeof serverErrors]
  if (typeof text === 'string') return text
  try {
    return text(shown(params))
  } catch {
    return undefined
  }
}
