/** The hosts typed into a domain field: separated by commas, without scheme, path or a doubled entry. */
export function parseHosts(value: string): string[] {
  const hosts = value.split(',').map((host) => host.trim().replace(/^https?:\/\//i, '').replace(/\/.*$/, '')).filter(Boolean)
  return hosts.filter((host, index) => hosts.findIndex((other) => other.toLowerCase() === host.toLowerCase()) === index)
}

/** The same site with or without "www.": undefined for an IP address, localhost, a wildcard and a name without a dot. */
export function twinHost(host: string): string | undefined {
  const name = host.toLowerCase()
  if (!/^[^\s*:.]+(\.[^\s*:.]+)+$/.test(name) || /^[\d.]+$/.test(name) || name.endsWith('.localhost')) return undefined
  const twin = name.startsWith('www.') ? name.slice(4) : `www.${name}`
  return twin.includes('.') ? twin : undefined
}

const covers = (allowed: string, host: string) => {
  const name = allowed.toLowerCase()
  return name === host || (name.startsWith('*.') && host.endsWith(name.slice(1)))
}

/** The twins the typed hosts do not accept yet: the server compares host names exactly. */
export function missingTwins(hosts: string[]): string[] {
  const twins = hosts.flatMap((host) => twinHost(host) ?? [])
  return twins.filter((twin, index) => twins.indexOf(twin) === index && !hosts.some((host) => covers(host, twin)))
}

/** A name that means "this computer" wherever it is opened: localhost, 127.x.x.x, [::1] and 0.0.0.0. */
export function isLoopback(host: string): boolean {
  const name = host.toLowerCase().replace(/^\*\./, '').replace(/:\d+$/, '')
  return name === 'localhost' || name.endsWith('.localhost') || name === '[::1]' || name === '0.0.0.0' || /^127(\.\d+){3}$/.test(name)
}

/** An address that only the own network knows: 10.x, 172.16.x to 172.31.x, 192.168.x, their IPv6 kin and a name without a dot. */
export function isPrivateHost(host: string): boolean {
  const name = host.toLowerCase().replace(/:\d+$/, '')
  if (name.startsWith('[')) return /^\[(f[cd]|fe[89ab])/.test(name)
  return /^(10|192\.168|172\.(1[6-9]|2\d|3[01]))(\.\d+){2,3}$/.test(name) && name.split('.').length === 4 || /^[^.*]+$/.test(name) && !isLoopback(name)
}
