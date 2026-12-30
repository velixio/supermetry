import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Field, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { CopyButton, useCopyStatus } from '@/features/settings/InstallRecipes'
import { en } from '@/messages/en'
import { pagesSiteSites } from '@/messages/pagesSiteSites'
import { uiFlows } from '@/messages/uiFlows'

export function PublicIngestKey({ value, prefix }: { value?: string; prefix: string }) {
  return (
    <div className="flex min-w-0 flex-wrap items-center gap-2">
      {value ? (
        <textarea dir="ltr" aria-label={pagesSiteSites.appKey.ingestKey} readOnly rows={1} value={value}
          className="field-sizing-content min-w-0 max-w-full resize-none bg-transparent font-mono break-all"
          onFocus={(event) => event.currentTarget.select()} />
      ) : <code dir="ltr" className="break-all select-all">{`smk_${prefix}…`}</code>}
      {value ? <CopyButton key={value} value={value} label={pagesSiteSites.appKey.copyKey} /> : null}
    </div>
  )
}

export function AppKeyDialog({ appId, ingestKey, onClose }: { appId: string; ingestKey: string; onClose: () => void }) {
  const t = pagesSiteSites.appKey
  const { copied, copy } = useCopyStatus()
  const snippet = `SUPERMETRY_APP_ID=${appId}\nSUPERMETRY_INGEST_KEY=${ingestKey}\n# header on every report: X-Supermetry-Key: ${ingestKey}`
  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : onClose())}>
      <DialogContent onEscapeKeyDown={(event) => event.preventDefault()} onInteractOutside={(event) => event.preventDefault()} showCloseButton={false} className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>{t.title}</DialogTitle>
          <DialogDescription>{t.description}</DialogDescription>
        </DialogHeader>
        <div data-slot="app-key-body" className="flex max-h-[max(12rem,calc(100dvh-16rem))] min-w-0 flex-col gap-4 overflow-y-auto">
        <Field>
          <FieldLabel htmlFor="app-ingest-key">{t.ingestKey}</FieldLabel>
          <Input id="app-ingest-key" readOnly value={ingestKey} onFocus={(event) => event.currentTarget.select()} />
        </Field>
        <pre dir="ltr" className="whitespace-pre-wrap break-all rounded-lg bg-muted p-3 text-xs"><code>{snippet}</code></pre>
        </div>
        {copied ? <p role="status" className="text-sm text-muted-foreground">{copied === 'yes' ? uiFlows.common.copied : uiFlows.common.copyManual}</p> : null}
        <DialogFooter>
          <Button type="button" onClick={() => void copy(ingestKey)}>{t.copyKey}</Button>
          <Button type="button" variant="outline" onClick={() => void copy(snippet)}>{t.copySnippet}</Button>
          <Button type="button" variant="outline" onClick={onClose}>{en.common.close}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
