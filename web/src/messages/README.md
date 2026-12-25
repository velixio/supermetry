# Dashboard translations

The dashboard is in English, plus machine-assisted Spanish (`es`), German (`de`), French (`fr`), Brazilian
Portuguese (`pt`), Italian (`it`), Dutch (`nl`), Polish (`pl`), Turkish (`tr`), Russian (`ru`), Arabic (`ar`),
Hindi (`hi`), Bengali (`bn`), Indonesian (`id`), Simplified Chinese (`zh`), Japanese (`ja`) and Korean (`ko`).
None has been reviewed by a native speaker yet (`reviewed: false` in `lib/i18n/manifest.ts`), so the picker marks them as machine-assisted. `en-XA` is a pseudo-locale for layout tests.
User-facing docs: `reference/localization` on the website.

## Where text lives
- `messages/en.ts` is the main English catalogue. Every page loads it before it shows anything, so keep text that only one
  area uses out of it (`mainAdmin.ts`, `mainLinks.ts` and so on came from there); `messages/<name>.ts` are catalogues loaded with their feature.
  Each exports an object named after the file and calls `registerCatalogue`. Components read from it when they
  render (`const t = appsCore.attachments`), never at module scope.
- Translations: one file per language, `messages/locales/<code>.json`. It is flat: the key is
  `<catalogue>.<path>`, the value is the translated text, e.g. `"appsCore.attachments.title": "Anhänge"`.
  Each file is built into its own `locale-<code>` chunk, which is loaded only when that language is used.
- A message with values is a template: `fmt('{count} sites', (count: number) => ({ count }))`. The function's
  arguments become named values, and the translation is a template over the same names. Templates support
  `{name}`, `{n, plural, one {…} other {# …}}` (forms from `Intl.PluralRules`, so Russian and Polish few/many and the
  six Arabic forms work) and `{x, select, a {…} none {…} other {…}}`, where `none` matches an empty value.
- A sentence with a link or code in the middle is split into named parts, and the component joins them.
- `messages/translated-from.json` records the English each translation was made from, so changed English shows up
  as stale.

## Adding or changing text
1. Add the English to a catalogue and read it in the component. Do not write text directly in JSX:
   `lib/i18n/hardcoded.test.ts` fails when a file has more hard-coded text than `lib/i18n/hardcoded-baseline.json`
   allows. After moving text out of a file, run `bun scripts/i18n-baseline.mjs` to lower its count.
2. In `web/`, `bun scripts/i18n.ts status` counts new and stale strings per language. `bun scripts/i18n.ts todo`
   writes them to `i18n-todo.json` (not committed), each with its English and an empty `translation`.
3. Fill in the translations, by hand or with a model, then `bun scripts/i18n.ts apply i18n-todo.json`. It checks
   each one, writes it to the language files and updates `translated-from.json`.
4. `bunx vitest run src/messages/locales` fails on a missing or extra key, on stale English, on placeholders or
   plural forms that do not fit the template or the language, and on a file in which 25% or more of the strings are
   identical to English.

## Right to left
Arabic sets `dir="rtl"` on the page (`initI18n`), wraps the app in Radix's `Direction.Provider` (`main.tsx`) and puts
the sidebar on the right (`components/ui/sidebar.tsx`). Write spacing and position with logical classes (`ms-`, `me-`,
`ps-`, `pe-`, `inset-s-`, `inset-e-`, `text-start`, `text-end`, `border-s`), not `ml-`, `pr-`, `left-` or `text-left`.
Keep `left-1/2` with a translate for centering, and keep classes behind `data-[side=…]` variants physical.

Values from the user's data (paths, event names, campaigns) and raw API values stay as they are. Country names come
from `Intl.DisplayNames` and follow the language. Emails, alerts and scheduled reports are still English.

## The language pickers
The account menu's Language submenu (`components/LanguageMenu.tsx`) shows each language's flag
(`flag` in the manifest; `scripts/copy-flags.mjs` copies the flag images to `public/flags/`), its own name and its
English name. The Profile setting (`features/settings/AccountProfilePage.tsx`) uses `localeOptionLabel`, e.g.
"Deutsch — German". Off English, both also say "Language" in English, so someone who picked a language they cannot read can switch back.
`lib/i18n/i18n.test.ts` fails if a language in `pickerLocales` has no flag or English label.

## Adding a language
1. `lib/i18n/intl.ts`: add the code to `LocaleCode` and `supportedLocales` (browser detection reads them), and map
   it in `intlTags` if its Intl locale differs (for example `hi-IN-u-nu-latn` to keep the digits 0-9). A right-to-left
   language also goes in `isRightToLeft`.
2. `lib/i18n/manifest.ts`: add an entry with `label`, `nativeName`, `flag` and `reviewed: false`, and add the code to
   `pickerLocales`.
3. Server: add the code to the locale enum in `internal/api/openapi.yaml` (two places), to `SupportedLocales` in
   `internal/platform/store/users.go` and to the error message in
   `internal/platform/http/handlers_account_selfservice.go`. Then run `go generate ./internal/api/` and, in `web/`,
   `bun run gen:api`.
4. Add the code to `locales` in `messages/locales/locales.test.ts`, create `messages/locales/<code>.json` with `{}`
   and fill it with `bun scripts/i18n.ts todo` and `apply`.
5. Run the tests and `bun run build`: the initial JavaScript must stay under its budget. Translations are loaded
   separately, so a new language does not add to it.
