import { Check, Copy } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { useCopyStatus } from '@/features/settings/InstallRecipes'
import { uiFlows } from '@/messages/uiFlows'

type ValueProps = {
  label: string; value: string; copyLabel: string; purpose?: string
}

export function InstallationValue(props: ValueProps) {
  // A pending clipboard write belongs only to the value that started it.
  return <ValueRow key={props.value} {...props} />
}

function ValueRow({ label, value, copyLabel, purpose }: ValueProps) {
  const { copied, copy } = useCopyStatus()
  const buttonText = copied === 'yes' ? uiFlows.common.copied : uiFlows.common.copy
  // Voice commands must match the visible text, even when translations use different verbs.
  const accessibleName = copyLabel.includes(buttonText) ? copyLabel : `${buttonText} · ${label}`
  return (
    <div className="grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 gap-y-1 px-4 py-2 md:grid-cols-[11rem_minmax(0,1fr)_auto]">
      <div className="text-sm font-medium">
        {label}
        {purpose && <span className="ms-2 text-xs font-normal text-muted-foreground md:ms-0 md:block">{purpose}</span>}
      </div>
      <textarea dir="ltr" aria-label={label} readOnly rows={1} value={value} onFocus={(event) => event.currentTarget.select()}
        className="col-span-2 field-sizing-content min-w-0 resize-none bg-transparent font-mono text-xs break-all md:col-span-1 md:text-[13px]" />
      <Button type="button" variant="outline" size="sm" aria-label={accessibleName} title={copyLabel}
        className="col-start-2 row-start-1 min-w-20 max-sm:min-h-10 md:col-start-3" onClick={() => void copy(value)}>
        {copied === 'yes' ? <Check /> : <Copy />}
        {buttonText}
      </Button>
      {copied && <span role="status" className={copied === 'yes' ? 'sr-only' : 'col-span-full text-sm'}>{copied === 'yes' ? uiFlows.common.copied : uiFlows.common.copyManual}</span>}
    </div>
  )
}
