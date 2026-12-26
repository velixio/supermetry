import { TimesIn } from '@/components/TimesIn'
import { knownZone } from '@/lib/format'
import { browserZone } from '@/lib/localTime'

/** Names the zone of the repository, in which its pages show all times, when the browser has another one. */
export function RepoZone({ timeZone }: { timeZone: string }) {
  return knownZone(timeZone) === browserZone() ? null : <TimesIn timeZone={timeZone} />
}
