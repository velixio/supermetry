import { fmt } from '@/lib/format'
import { formatNumber } from '@/lib/i18n/intl'
import { appsMoreIssues as t } from '@/messages/appsMoreIssues'

function duration(days: number) {
  return formatNumber(days, { style: 'unit', unit: 'day', unitDisplay: 'long' })
}

export function Sparkline({ values, period }: { values: number[]; period?: string }) {
  // Keep complete groups of days. Prime-length ranges need daily bars.
  let count = Math.max(1, Math.min(40, values.length))
  while (values.length % count !== 0) count--
  const days = values.length > 40 * count ? count : Math.max(1, values.length / count)
  const bars: number[] = []
  for (let i = 0; i < values.length; i += days) {
    bars.push(values.slice(i, i + days).reduce((sum, value) => sum + value, 0))
  }
  const max = Math.max(...bars, 0)
  const step = 80 / Math.max(bars.length, 1)
  const width = Math.min(8, Math.max(1, step - 1))
  const label = [t.table.trend, period ?? duration(values.length), `${t.table.events} / ${duration(days)}`, ...bars.map((value) => fmt.number(value))]
  return (
    <svg role="img" aria-label={label.join(' · ')} width="80" height="20" viewBox="0 0 80 20" className="text-chart-1">
      {max === 0 ? <path d="M0 19H80" stroke="currentColor" /> : bars.map((value, index) => {
        if (!value) return null
        const height = Math.max(2, Math.round(20 * value / max))
        return <rect key={index} x={(index + 0.5) * step - width / 2} y={20 - height} width={width} height={height} fill="currentColor" />
      })}
    </svg>
  )
}
