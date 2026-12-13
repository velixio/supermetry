// Rewrites src/lib/i18n/hardcoded-baseline.json: how many pieces of interface text each component still
// writes directly instead of reading from a message catalogue. Run it after moving text into a catalogue:
//   bun scripts/i18n-baseline.mjs
import { readdirSync, readFileSync, statSync, writeFileSync } from 'node:fs'

import { findHardcodedText } from '../src/lib/i18n/hardcoded.ts'

const walk = (dir) => readdirSync(dir).flatMap((name) => {
  const path = `${dir}/${name}`
  return statSync(path).isDirectory() ? walk(path) : [path]
})
const baseline = {}
let total = 0
for (const file of walk('src').filter((f) => f.endsWith('.tsx') && !f.endsWith('.test.tsx') && !f.startsWith('src/test/')).sort()) {
  const count = findHardcodedText(file, readFileSync(file, 'utf8')).length
  if (count > 0) baseline[file] = count
  total += count
}
writeFileSync('src/lib/i18n/hardcoded-baseline.json', `${JSON.stringify(baseline, null, 2)}\n`)
console.log(`${total} hard-coded texts in ${Object.keys(baseline).length} files`)
