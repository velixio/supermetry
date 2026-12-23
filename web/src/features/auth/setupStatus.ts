import { createAuthConfigApi, type AuthConfig } from './api'

/** True when a self-hoster still has to open the setup link; an operator does that for a managed instance. */
export const needsSetupHelp = (config: AuthConfig) => config.setup_required === true && config.managed !== true

/** Asks the server; a failed request is not a reason to claim that there is no account. */
export async function fetchNeedsSetupHelp(): Promise<boolean> {
  try { return needsSetupHelp(await createAuthConfigApi()()) } catch { return false }
}
