import { LanguagesIcon } from 'lucide-react'

import {
  DropdownMenuRadioGroup, DropdownMenuRadioItem, DropdownMenuSub, DropdownMenuSubContent, DropdownMenuSubTrigger,
} from '@/components/ui/dropdown-menu'
import { useSaveLocalePreference } from '@/features/settings/useSaveLocalePreference'
import { activeLocaleCode, languageWordInEnglish, manifest, pickerLocales, type LocaleCode } from '@/lib/i18n'
import { countryFlagSrc } from '@/lib/country'
import { en } from '@/messages/en'
import { ui } from '@/messages/ui'

/** Account-menu submenu that switches the interface language the same way the account profile card does. */
export function LanguageSubmenu({ locale }: { locale: LocaleCode | '' }) {
  const { save, isPending } = useSaveLocalePreference()
  // A stored value the picker does not offer shows as Browser default, like the profile card's select.
  const current: LocaleCode | '' = (pickerLocales as readonly string[]).includes(locale) ? locale : ''
  return (
    <DropdownMenuSub>
      <DropdownMenuSubTrigger disabled={isPending}>
        <LanguagesIcon aria-hidden="true" />
        {ui.language.menu}
        {/* The English word stays next to the translation, so the menu can be found from any language. */}
        {activeLocaleCode() !== 'en' && ui.language.menu !== languageWordInEnglish && <span className="text-muted-foreground" lang="en">· {languageWordInEnglish}</span>}
      </DropdownMenuSubTrigger>
      <DropdownMenuSubContent>
        <DropdownMenuRadioGroup value={current} onValueChange={(value) => { if (value !== current) save(value as LocaleCode | '') }}>
          <DropdownMenuRadioItem value="" disabled={isPending}>{en.language.browserDefault}</DropdownMenuRadioItem>
          {pickerLocales.map((code) => (
            <DropdownMenuRadioItem key={code} value={code} disabled={isPending}>
              {manifest[code].flag && <img src={countryFlagSrc(manifest[code].flag)} alt="" width={18} height={12} className="h-3 w-[18px] shrink-0 rounded-[2px] object-cover" />}
              <span lang={code}>{manifest[code].nativeName}</span>
              {manifest[code].label !== manifest[code].nativeName && <span className="text-muted-foreground" lang="en">{manifest[code].label}</span>}
              {!manifest[code].reviewed && <span className="text-muted-foreground text-xs">{en.language.machineTranslated}</span>}
            </DropdownMenuRadioItem>
          ))}
        </DropdownMenuRadioGroup>
      </DropdownMenuSubContent>
    </DropdownMenuSub>
  )
}
