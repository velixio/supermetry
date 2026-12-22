// The issue search can name a person (user:4821) and is part of the page address. These helpers keep that ID out of
// the places that copy an address: what the browser stores, and the page to return to after signing in.

/** Whether a search has a user: term. Errs on the side of yes: "user:" inside a quoted value counts too. */
const namesUser = (query: string) => /user(\.id)?:/i.test(query)

/** Removes the `query` parameter from a path with an optional query string and hash, when `drop` says so. */
function dropQuery(href: string, drop: (query: string) => boolean): string {
  const [, path, search = '', hash = ''] = /^([^?#]*)(\?[^#]*)?(#.*)?$/s.exec(href) ?? [undefined, href]
  const params = new URLSearchParams(search)
  if (!params.getAll('query').some(drop)) return href
  params.delete('query')
  const rest = params.toString()
  return path + (rest && `?${rest}`) + hash
}

/** An address without its search, for storage. */
export const withoutSearchQuery = (href: string) => dropQuery(href, () => true)

/** An address without a search that names a user; any other search stays. */
export const withoutUserSearch = (href: string) => dropQuery(href, namesUser)
