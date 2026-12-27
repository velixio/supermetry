import { mainAdmin } from '@/messages/mainAdmin'
import { useAdminSettings, useUpdateAdminSettings } from './adminApi'
import { AdminPage, ErrorLine } from './AdminCommon'

export function AdminSettingsPage() {
  const settings = useAdminSettings()
  const update = useUpdateAdminSettings()
  return (
    <AdminPage title={mainAdmin.settings}>
      <ErrorLine error={settings.error ?? update.error} />
      {settings.isPending ? <p role="status" className="text-sm text-muted-foreground">{mainAdmin.loading}</p> : null}
      {settings.data ? (
        <div className="flex max-w-xl flex-col gap-5 rounded-lg bg-card p-4">
          <label className="flex flex-col gap-1 text-sm font-medium">
            {mainAdmin.signupMode}
            <select className="max-sm:min-h-11 rounded-lg border border-input bg-background px-3" value={settings.data.signup_mode} disabled={update.isPending}
              onChange={(event) => update.mutate({ signup_mode: event.target.value as 'invite' | 'open' })}>
              <option value="invite">{mainAdmin.signupInvite}</option>
              <option value="open">{mainAdmin.signupOpen}</option>
            </select>
          </label>
          <label className="flex max-sm:min-h-11 items-center gap-3 text-sm font-medium">
            <input type="checkbox" className="size-5" aria-describedby="replay-visibility-help" checked={settings.data.replay_visible} disabled={update.isPending}
              onChange={(event) => update.mutate({ replay_visible: event.target.checked })} />
            {mainAdmin.replayVisible}
          </label>
          <p id="replay-visibility-help" className="text-sm text-muted-foreground">{mainAdmin.replayVisibleHelp}</p>
          {update.isSuccess ? <p role="status" className="text-sm text-muted-foreground">{mainAdmin.saved}</p> : null}
        </div>
      ) : null}
    </AdminPage>
  )
}
