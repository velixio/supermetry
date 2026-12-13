import { useQuery } from '@tanstack/react-query'
import { shell } from '@/messages/shell'

type Source = 'dbip' | 'maxmind'

// MaxMind's license asks for attribution and gives this sentence as its example. The footer shows
// a short link in the same style as the DB-IP credit and keeps the full sentence as its hover text.
const maxmindNotice = 'This product includes GeoLite Data created by MaxMind, available from https://www.maxmind.com.'

// The credit each geolocation provider's license asks for. DB-IP's database is bundled with
// Supermetry; MaxMind's GeoLite data is downloaded by the operator when they configure an
// account, and its license says to credit MaxMind wherever the data is used.
async function fetchGeoIPSource(): Promise<Source> {
  const response = await fetch('/api/private/auth/config', { credentials: 'same-origin' })
  if (!response.ok) throw new Error('config unavailable')
  const config = (await response.json()) as { geoip_source?: unknown }
  return config.geoip_source === 'maxmind' ? 'maxmind' : 'dbip'
}

export function GeolocationCredit() {
  const { data, isPending, isError } = useQuery({
    queryKey: ['auth-config', 'geoip-source'],
    queryFn: fetchGeoIPSource,
    staleTime: Infinity,
    retry: false,
  })

  // Show nothing while the source is unknown, so the wrong provider is never credited.
  if (isPending) return null
  const source: Source = isError ? 'dbip' : data

  if (source === 'maxmind') {
    return (
      <a
        className="underline-offset-4 hover:text-foreground hover:underline"
        href="https://www.maxmind.com"
        rel="noreferrer"
        target="_blank"
        title={maxmindNotice}
      >
        {shell.geolocation.maxmind}
      </a>
    )
  }
  return (
    <a className="underline-offset-4 hover:text-foreground hover:underline" href="https://db-ip.com">
      {shell.geolocation.dbip}
    </a>
  )
}
