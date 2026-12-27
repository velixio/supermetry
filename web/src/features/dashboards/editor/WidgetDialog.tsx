import { useState, type FormEvent } from 'react'

import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Field, FieldDescription, FieldGroup, FieldLabel, FieldLegend, FieldSet } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { useFunnels } from '@/features/funnels/api'
import { useObsMetrics } from '@/features/obs/metrics/api'
import { aggsByKind, intervals, type Agg, type Interval, type ObsMetricWidgetQuery } from '@/features/obs/metrics/metricQuery'
import { dashboardView } from '@/messages/dashboardView'
import { dashEdit } from '@/messages/dashEdit'
import { isNonPageMetric } from '@/lib/chart'
import { en } from '@/messages/en'
import { obsMetrics } from '@/messages/obsMetrics'

import type { DashboardWidget } from '../api'
import {
  allMetrics, defaultConfig, defaultSize, dimensions, kindRules, kindsFor, periods, trafficMetrics, validateDraft,
  type Kind, type Metric,
} from './model'
import { humanize, issueText, widgetLabel } from './text'

const t = dashEdit
const inherit = 'inherit'
const property = '__property'

type WidgetDialogProps = {
  siteId: number
  siteKind?: string
  mode: 'add' | 'edit'
  /** The widget being added (with a fresh id) or edited. */
  widget: DashboardWidget
  onSubmit: (widget: DashboardWidget) => void
  onClose: () => void
}

function Pick({ id, label, value, onChange, options }: {
  id: string
  label: string
  value: string
  onChange: (value: string) => void
  options: Array<{ value: string; label: string }>
}) {
  return (
    <Field>
      <FieldLabel htmlFor={id}>{label}</FieldLabel>
      <Select value={value} onValueChange={onChange}>
        <SelectTrigger className="max-sm:min-h-11 w-full sm:min-h-9" id={id}><SelectValue /></SelectTrigger>
        <SelectContent>
          <SelectGroup>
            {options.map((option) => <SelectItem key={option.value} value={option.value}>{option.label}</SelectItem>)}
          </SelectGroup>
        </SelectContent>
      </Select>
    </Field>
  )
}

/** Dialog for the kind-specific options of one widget; used to add a widget and to edit it. */
export function WidgetDialog({ siteId, siteKind, mode, widget, onSubmit, onClose }: WidgetDialogProps) {
  const funnels = useFunnels(siteId)
  const obsMetricList = useObsMetrics(siteId, draftIsObs(widget, siteKind))
  const [draft, setDraft] = useState<DashboardWidget>(widget)
  const [propKey, setPropKey] = useState(widget.config?.dimension?.startsWith('prop:') ? widget.config.dimension.slice(5) : '')
  const [errors, setErrors] = useState<string[]>([])
  const rule = kindRules[draft.kind]
  const config = draft.config ?? {}
  const kpi = draft.kind === 'kpi_strip'
  const unsupported = rule.metric === 'series' && config.metric !== undefined && !isNonPageMetric(config.metric)
  const hasPageMetrics = kpi && config.metrics?.some((metric) => !isNonPageMetric(metric))
  const setConfig = (patch: NonNullable<DashboardWidget['config']>) => setDraft({ ...draft, config: { ...config, ...patch } })
  const dimensionChoice = config.dimension?.startsWith('prop:') ? property : (config.dimension ?? 'page')

  const changeKind = (kind: Kind) => {
    setErrors([])
    setDraft({ ...draft, kind, ...defaultSize(kind), config: defaultConfig(kind, funnels.data?.[0]?.id) })
  }

  const submit = (event: FormEvent) => {
    event.preventDefault()
    if (unsupported) return
    const trimmed = draft.title?.trim()
    const candidate: DashboardWidget = { ...draft, title: trimmed ? trimmed : undefined }
    if (!candidate.title) delete candidate.title
    if (rule.limit && config.limit === undefined) candidate.config = { ...config, limit: kindRules[draft.kind].dimension ? 10 : 5 }
    const issues = validateDraft(
      { name: 'x', layout: { schema_version: 1, widgets: [{ ...candidate, y: 0 }] } },
      issueText,
      widgetLabel,
    ).filter((issue) => issue.field === candidate.id)
    if (issues.length > 0) {
      setErrors(issues.map((issue) => issue.message))
      return
    }
    onSubmit(candidate)
  }

  const metricList = rule.metric === 'traffic' ? trafficMetrics : allMetrics.filter(isNonPageMetric)
  const toggleMetric = (metric: Metric, on: boolean) => {
    const current = config.metrics ?? []
    setConfig({ metrics: on ? [...current, metric] : current.filter((item) => item !== metric) })
  }

  return (
    <Dialog open onOpenChange={(open) => { if (!open) onClose() }}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{mode === 'add' ? t.addTitle : t.editTitle(widgetLabel(widget))}</DialogTitle>
          <DialogDescription>{t.kindNotes[draft.kind]}</DialogDescription>
        </DialogHeader>
        <form className="flex flex-col gap-4" noValidate onSubmit={submit}>
          <FieldGroup>
            {mode === 'add' ? (
              <Pick id="widget-kind" label={t.kindLabel} value={draft.kind} onChange={(value) => changeKind(value as Kind)}
                options={kindsFor(siteKind).map((kind) => ({ value: kind, label: t.kinds[kind] }))} />
            ) : null}
            <Field>
              <FieldLabel htmlFor="widget-title">{t.titleLabel}</FieldLabel>
              <Input className="max-sm:min-h-11" id="widget-title" maxLength={120} value={draft.title ?? ''} onChange={(event) => setDraft({ ...draft, title: event.target.value })} />
              <FieldDescription>{t.titleHint}</FieldDescription>
            </Field>
            <Pick id="widget-period" label={t.periodLabel} value={draft.period ?? inherit}
              onChange={(value) => setDraft({ ...draft, period: value === inherit ? undefined : (value as DashboardWidget['period']) })}
              options={[{ value: inherit, label: t.periodInherit }, ...periods.map((period) => ({ value: period, label: en.dashboard.periods[period] }))]} />

            {unsupported ? <FieldDescription role="alert">{en.dashView.seriesPageMetrics}</FieldDescription> : null}
            {rule.metric ? (
              <Pick id="widget-metric" label={t.metricLabel} value={unsupported ? '' : config.metric ?? 'visitors'} onChange={(value) => setConfig({ metric: value as Metric })}
                options={metricList.map((metric) => ({ value: metric, label: dashboardView.kpi.labels[metric] }))} />
            ) : null}

            {rule.metrics ? (
              <FieldSet>
                <FieldLegend variant="label">{t.metricsLabel(...rule.metrics)}</FieldLegend>
                {hasPageMetrics ? <FieldDescription>{en.dashView.kpiPageMetrics}</FieldDescription> : null}
                <div className="grid grid-cols-1 gap-1 sm:grid-cols-2">
                  {allMetrics.map((metric) => {
                    const checked = config.metrics?.includes(metric) ?? false
                    if (kpi && !checked && !isNonPageMetric(metric)) return null
                    const full = !checked && (config.metrics?.length ?? 0) >= rule.metrics![1]
                    return (
                      <Field className="max-sm:min-h-11" key={metric} orientation="horizontal">
                        <Checkbox checked={checked} disabled={full} id={`widget-metric-${metric}`} onCheckedChange={(value) => toggleMetric(metric, value === true)} />
                        <FieldLabel htmlFor={`widget-metric-${metric}`}>{kpi ? dashboardView.kpi.labels[metric] : humanize(metric)}</FieldLabel>
                      </Field>
                    )
                  })}
                </div>
              </FieldSet>
            ) : null}

            {rule.dimension ? (
              <>
                <Pick id="widget-dimension" label={t.dimensionLabel} value={dimensionChoice}
                  onChange={(value) => {
                    if (value === property) setConfig({ dimension: propKey.trim() ? `prop:${propKey.trim()}` : '' })
                    else setConfig({ dimension: value })
                  }}
                  options={[...dimensions.map((dimension) => ({ value: dimension, label: humanize(dimension) })), { value: property, label: t.propertyOption }]} />
                {dimensionChoice === property ? (
                  <Field>
                    <FieldLabel htmlFor="widget-property">{t.propertyLabel}</FieldLabel>
                    <Input className="max-sm:min-h-11" id="widget-property" maxLength={55} value={propKey}
                      onChange={(event) => { setPropKey(event.target.value); setConfig({ dimension: event.target.value.trim() ? `prop:${event.target.value.trim()}` : '' }) }} />
                  </Field>
                ) : null}
              </>
            ) : null}

            {rule.limit ? (
              <Field>
                <FieldLabel htmlFor="widget-limit">{t.limitLabel}</FieldLabel>
                <Input className="max-sm:min-h-11" id="widget-limit" inputMode="numeric" max={50} min={1} type="number"
                  value={config.limit ?? ''} onChange={(event) => setConfig({ limit: event.target.value === '' ? undefined : Number(event.target.value) })} />
              </Field>
            ) : null}

            {rule.funnel ? (
              funnels.data && funnels.data.length === 0 ? (
                <p className="text-sm text-muted-foreground" role="status">{t.funnelNone}</p>
              ) : (
                <Field>
                  <FieldLabel htmlFor="widget-funnel">{t.funnelLabel}</FieldLabel>
                  <Select value={config.funnel_id ? String(config.funnel_id) : ''} onValueChange={(value) => setConfig({ funnel_id: Number(value) })}>
                    <SelectTrigger className="max-sm:min-h-11 w-full sm:min-h-9" id="widget-funnel"><SelectValue placeholder={t.funnelPlaceholder} /></SelectTrigger>
                    <SelectContent>
                      <SelectGroup>
                        {(funnels.data ?? []).map((funnel) => <SelectItem key={funnel.id} value={String(funnel.id)}>{funnel.name}</SelectItem>)}
                      </SelectGroup>
                    </SelectContent>
                  </Select>
                </Field>
              )
            ) : null}
            {rule.obs ? <ObsFields config={config} metrics={obsMetricList.data ?? []} onChange={(query, chart) => setConfig({ query, chart })} /> : null}
          </FieldGroup>
          {errors.length > 0 ? (
            <ul className="list-disc ps-5 text-sm text-destructive" role="alert">{errors.map((message) => <li key={message}>{message}</li>)}</ul>
          ) : null}
          <DialogFooter className="gap-2">
            <Button className="max-sm:min-h-11" type="button" variant="outline" onClick={onClose}>{t.cancel}</Button>
            <Button className="max-sm:min-h-11" type="submit" disabled={unsupported}>{mode === 'add' ? t.addConfirm : t.apply}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

/** Custom metric widgets exist on app projects; the metric list is only loaded there. */
function draftIsObs(widget: DashboardWidget, siteKind?: string): boolean {
  return siteKind === 'app' || widget.kind === 'obs_metric'
}

const noGroup = '__none'

/** Options of an obs_metric widget: metric, aggregation, group-by, step and chart type (the time range comes from the dashboard). */
function ObsFields({ config, metrics, onChange }: {
  config: NonNullable<DashboardWidget['config']>
  metrics: Array<{ name: string; kind: keyof typeof aggsByKind; attribute_keys: string[] }>
  onChange: (query: ObsMetricWidgetQuery, chart: 'line' | 'bar') => void
}) {
  const query: ObsMetricWidgetQuery = config.query ?? { name: '', agg: 'avg', interval: '1h' }
  const chart = config.chart === 'bar' ? 'bar' : 'line'
  const info = metrics.find((metric) => metric.name === query.name)
  const aggs = info ? aggsByKind[info.kind] : []
  const keys = info?.attribute_keys ?? []
  const change = (patch: Partial<ObsMetricWidgetQuery>) => onChange({ ...query, ...patch }, chart)
  return (
    <>
      <Pick id="widget-obs-name" label={obsMetrics.metric} value={query.name} onChange={(name) => {
        const next = metrics.find((metric) => metric.name === name)
        const allowed = next ? aggsByKind[next.kind] : []
        const agg: Agg = allowed.includes(query.agg) ? query.agg : (allowed[0] ?? 'avg')
        onChange({ name, agg, interval: query.interval }, chart)
      }} options={metrics.map((metric) => ({ value: metric.name, label: metric.name }))} />
      <Pick id="widget-obs-agg" label={obsMetrics.aggregation} value={aggs.includes(query.agg) ? query.agg : ''} onChange={(agg) => change({ agg: agg as Agg })}
        options={aggs.map((agg) => ({ value: agg, label: obsMetrics.aggs[agg] }))} />
      <Pick id="widget-obs-group" label={obsMetrics.groupBy} value={query.group_by?.[0] ?? noGroup}
        onChange={(key) => change({ group_by: key === noGroup ? undefined : [key] })}
        options={[{ value: noGroup, label: obsMetrics.none }, ...keys.map((key) => ({ value: key, label: key }))]} />
      <Pick id="widget-obs-interval" label={obsMetrics.interval} value={query.interval} onChange={(interval) => change({ interval: interval as Interval })}
        options={intervals.map((step) => ({ value: step, label: obsMetrics.intervals[step] }))} />
      <Pick id="widget-obs-chart" label={obsMetrics.chartType} value={chart} onChange={(next) => onChange(query, next as 'line' | 'bar')}
        options={[{ value: 'line', label: obsMetrics.line }, { value: 'bar', label: obsMetrics.bar }]} />
    </>
  )
}
