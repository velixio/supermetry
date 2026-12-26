import type { SiteSettings } from '@/lib/replay-api'
import { pagesSiteReplay } from '@/messages/pagesSiteReplay'

/** Why nobody is recorded although the instance and the project permit it, or undefined. */
export function replayOffReason(settings?: Pick<SiteSettings, 'restrictions'>): string | undefined {
  const t = pagesSiteReplay
  if (settings?.restrictions?.includes('project_consent_never')) return t.notice.consentNever(t.settings.consentNever)
  if (settings?.restrictions?.includes('sample_rate_zero')) return t.notice.sampleRateZero
}
