import { Button } from '@/components/ui/button'
import { sso } from '@/messages/sso'

import { AuthScreen } from './AuthScreen'
import type { AuthConfig } from './api'
import { providerName, ssoErrorText, startHref } from './sso'
import { OutcomeMessage, wrapButton } from './SSOParts'

/** A visit to the provider failed while somebody is signed in here: says why, and who that is. */
export function StillSignedIn({ reason, email, next, config }: { reason: string; email: string; next: string; config?: AuthConfig | null }) {
  const name = providerName(config)
  return (
    <AuthScreen title={sso.signedIn.title} description={name}>
      <OutcomeMessage error>
        {ssoErrorText(reason, name, config?.password_signin)}
        {/* In the same message, so that it is read out too. */}
        {' '}<span className="mt-2 block wrap-anywhere">{sso.signedIn.body(email)}</span>
      </OutcomeMessage>
      <Button asChild className={wrapButton}><a href={next}>{sso.signedIn.open}</a></Button>
      {config?.sso ? <Button asChild variant="outline" className={wrapButton}><a href={startHref(next)}>{sso.continueWith(name)}</a></Button> : null}
    </AuthScreen>
  )
}
