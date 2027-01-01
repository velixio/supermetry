import { useEffect, useState, type FormEvent } from 'react'
import { PlusIcon } from 'lucide-react'

import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from '@/components/ui/dialog'
import { Field, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { useSuggestions, type Automatic } from '@/features/events/api'
import { CHANNELS } from '@/lib/channels'
import { countryName } from '@/lib/country'
import { countryOptions } from '@/lib/countryOptions'
import type { Filter, FilterOperator } from '@/lib/search'
import { interpolate } from '@/lib/i18n'
import { cn } from '@/lib/utils'
import { shellFilters } from '@/messages/shellFilters'

import { HeaderControlTip, headerIconButton, headerIconLabel } from './HeaderControlTip'

// Labels come from the shellFilters catalogue at render time, keyed by these values.
const dimensions = [
  'page', 'source', 'channel', 'country', 'region', 'city', 'browser', 'browser_version', 'os', 'os_version', 'device',
  'screen_size', 'language', 'hostname', 'utm_source', 'utm_medium', 'utm_campaign', 'utm_content', 'utm_term', 'event', 'property',
] as const

const screenSizes = ['mobile', 'tablet', 'laptop', 'desktop', 'large'] as const

const suggestionDelayMs = 250

// useDebounced holds back a fast-changing value so typing sends one
// suggestions request per pause instead of one per keystroke.
function useDebounced<T>(value: T, delayMs: number): T {
  const [debounced, setDebounced] = useState(value)
  useEffect(() => {
    const timer = setTimeout(() => setDebounced(value), delayMs)
    return () => clearTimeout(timer)
  }, [value, delayMs])
  return debounced
}

const operators: FilterOperator[] = ['is', 'is_not', 'contains', 'starts_with']
// Countries are stored as codes, so a part of the name would match nothing.
const countryOperators: FilterOperator[] = ['is', 'is_not']

function CountrySelect({ id, value, countries, onChange }: {
  id: string
  value: string
  countries: { code: string; name: string }[]
  onChange: (code: string) => void
}) {
  return (
    <select id={id} className="h-9 min-w-0 rounded-lg border bg-background px-3 text-sm" required value={value} onChange={(event) => onChange(event.target.value)}>
      <option value="">{shellFilters.picker.chooseCountry}</option>
      {countries.map(({ code, name }) => <option key={code} value={code}>{name}</option>)}
    </select>
  )
}

export function AddFilterPicker({
  siteId,
  orgId,
  dateRange,
  automatic,
  onAdd,
}: {
  siteId: number
  orgId: number
  dateRange: { from: string; to: string }
  automatic?: Automatic
  onAdd: (filter: Filter) => void
}) {
  const t = shellFilters.picker
  const [open, setOpen] = useState(false)
  const [dimension, setDimension] = useState<string>('page')
  const [propertyKey, setPropertyKey] = useState('')
  const [countryCode, setCountryCode] = useState('')
  const [operator, setOperator] = useState<FilterOperator>('is')
  const [value, setValue] = useState('')
  const actualDimension = dimension === 'property'
    ? propertyKey.trim() === '' ? '' : `prop:${propertyKey.trim()}`
    : dimension
  const placeNeedsCountry = actualDimension === 'region' || actualDimension === 'city'
  const isCountry = actualDimension === 'country'
  const countries = placeNeedsCountry || isCountry ? countryOptions() : []
  const suggestionDimension = useDebounced(actualDimension, suggestionDelayMs)
  const suggestionQuery = useDebounced(isCountry ? '' : value, suggestionDelayMs)
  const suggestions = useSuggestions(
    siteId,
    orgId,
    dateRange,
    suggestionDimension,
    suggestionQuery,
    open &&
      suggestionDimension !== '' &&
      suggestionDimension !== 'channel' &&
      suggestionDimension !== 'screen_size' &&
      actualDimension !== 'channel' &&
      actualDimension !== 'screen_size',
    automatic,
  )
  const channelSuggestions = actualDimension === 'channel'
    ? CHANNELS.filter((channel) =>
        channel.toLowerCase().includes(value.trim().toLowerCase()),
      )
    : []
  const screenSizeSuggestions = actualDimension === 'screen_size'
    ? screenSizes
        .map((size) => ({ value: size, label: shellFilters.screenSizes[size] }))
        .filter((size) => size.label.toLowerCase().includes(value.trim().toLowerCase()))
    : []

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const trimmed = value.trim()
    if (trimmed === '' || actualDimension === '' || (placeNeedsCountry && countryCode === '')) return
    onAdd({
      dimension: actualDimension,
      operator,
      values: placeNeedsCountry ? [trimmed, countryCode] : [trimmed],
    })
    setOpen(false)
    setValue('')
  }

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <HeaderControlTip label={t.addFilter}>
        <DialogTrigger asChild>
          <Button aria-label={t.addFilter} className={cn('text-muted-foreground hover:text-foreground', headerIconButton)} type="button" variant="ghost">
            <PlusIcon data-icon="inline-start" />
            <span className={headerIconLabel} data-control-label>{t.addFilter}</span>
          </Button>
        </DialogTrigger>
      </HeaderControlTip>
      <DialogContent>
        <form className="contents" onSubmit={submit}>
          <DialogHeader>
            <DialogTitle>{t.addFilter}</DialogTitle>
            <DialogDescription>{t.description}</DialogDescription>
          </DialogHeader>
          <FieldGroup>
            <Field>
              <FieldLabel htmlFor="filter-dimension">{t.dimension}</FieldLabel>
              <select
                id="filter-dimension"
                className="h-9 rounded-lg border bg-background px-3 text-sm"
                value={dimension}
                onChange={(event) => {
                  setDimension(event.target.value)
                  setPropertyKey('')
                  setCountryCode('')
                  setOperator('is')
                  setValue('')
                }}
              >
                {dimensions.map((item) => (
                  <option key={item} value={item}>{shellFilters.dimensions[item]}</option>
                ))}
              </select>
            </Field>
            {dimension === 'property' ? (
              <Field>
                <FieldLabel htmlFor="filter-property-key">{t.propertyKey}</FieldLabel>
                <Input
                  id="filter-property-key"
                  autoComplete="off"
                  value={propertyKey}
                  onChange={(event) => { setPropertyKey(event.target.value); setValue('') }}
                />
              </Field>
            ) : null}
            {placeNeedsCountry ? (
              <Field>
                <FieldLabel htmlFor="filter-country">{shellFilters.dimensions.country}</FieldLabel>
                <CountrySelect countries={countries} id="filter-country" value={countryCode} onChange={setCountryCode} />
              </Field>
            ) : null}
            <Field>
              <FieldLabel htmlFor="filter-operator">{t.operator}</FieldLabel>
              <select
                id="filter-operator"
                className="h-9 rounded-lg border bg-background px-3 text-sm"
                value={operator}
                onChange={(event) => setOperator(event.target.value as FilterOperator)}
              >
                {(isCountry ? countryOperators : operators).map((item) => <option key={item} value={item}>{shellFilters.operators[item]}</option>)}
              </select>
            </Field>
            <Field>
              <FieldLabel htmlFor="filter-value">{t.value}</FieldLabel>
              {isCountry
                ? <CountrySelect countries={countries} id="filter-value" value={value} onChange={setValue} />
                : <Input id="filter-value" autoComplete="off" value={value} onChange={(event) => setValue(event.target.value)} />}
              {actualDimension === 'channel' ? (
                <div className="flex flex-wrap gap-2" role="group" aria-label={t.suggestedValues}>
                  {channelSuggestions.map((channel) => (
                    <Button
                      key={channel}
                      aria-label={channel}
                      size="sm"
                      type="button"
                      variant="secondary"
                      onClick={() => setValue(channel)}
                    >
                      {channel}
                    </Button>
                  ))}
                </div>
              ) : actualDimension === 'screen_size' ? (
                <div className="flex flex-wrap gap-2" role="group" aria-label={t.suggestedValues}>
                  {screenSizeSuggestions.map((size) => (
                    <Button
                      key={size.value}
                      aria-label={size.label}
                      size="sm"
                      type="button"
                      variant="secondary"
                      onClick={() => setValue(size.value)}
                    >
                      {size.label}
                    </Button>
                  ))}
                </div>
              ) : suggestions.data && suggestions.data.length > 0 ? (
                <div className="flex flex-wrap gap-2" role="group" aria-label={t.suggestedValues}>
                  {suggestions.data.filter((suggestion) => !isCountry || suggestion.value !== '').map((suggestion) => {
                    const country = placeNeedsCountry ? suggestion.country : undefined
                    const label = isCountry ? countryName(suggestion.value) : country ? `${suggestion.value} (${countryName(country)})` : suggestion.value
                    return (
                      <Button
                        key={`${suggestion.value}|${country ?? ''}`}
                        aria-label={interpolate(t.suggestionCount, { value: label, count: suggestion.count })}
                        size="sm"
                        type="button"
                        variant="secondary"
                        onClick={() => { setValue(suggestion.value); if (country) setCountryCode(country) }}
                      >
                        {label}
                      </Button>
                    )
                  })}
                </div>
              ) : null}
            </Field>
          </FieldGroup>
          <DialogFooter>
            <DialogClose asChild><Button type="button" variant="outline">{t.cancel}</Button></DialogClose>
            <Button disabled={value.trim() === '' || actualDimension === '' || (placeNeedsCountry && countryCode === '')} type="submit">{t.apply}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
