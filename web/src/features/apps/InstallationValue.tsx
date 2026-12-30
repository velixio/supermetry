import { Check, Copy } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { useCopyStatus } from '@/features/settings/InstallRecipes'
import { uiFlows } from '@/messages/uiFlows'

export function InstallationValue({ label, value, copyLabel, purpose }: {
  label: string; value: string; copyLabel: string; purpose?: string
}) {
  const { copied, copy } = useCopyStatus()
  return (
    <div className="grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 gap-y-1 px-4 py-2 md:grid-cols-[11rem_minmax(0,1fr)_auto]">
      <div className="text-sm font-medium">
        {label}
        {purpose && <span className="ms-2 text-xs font-normal text-muted-foreground md:ms-0 md:block">{purpose}</span>}
      </div>
      <code dir="ltr" aria-label={label} className="col-span-2 min-w-0 break-all text-xs select-all md:text-[13px] md:col-span-1">{value}</code>
      <Button type="button" variant="outline" size="sm" aria-label={copyLabel} title={copyLabel}
        className="col-start-2 row-start-1 min-w-20 max-sm:min-h-10 md:col-start-3" onClick={() => void copy(value)}>
        {copied === 'yes' ? <Check /> : <Copy />}
        {copied === 'yes' ? uiFlows.common.copied : uiFlows.common.copy}
      </Button>
      {copied && <span role="status" className={copied === 'yes' ? 'sr-only' : 'col-span-full text-sm'}>{copied === 'yes' ? uiFlows.common.copied : uiFlows.common.copyManual}</span>}
    </div>
  )
}
