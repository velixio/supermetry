/**
 * Finds built files that import each other in a circle through static imports. In such a circle a file can run
 * before the one it needs, and the page then stops with an error, although the build itself passes.
 * `manifest` is the build manifest of Vite. Returns each circle as a list of files.
 */
export function importCircles(manifest) {
  const circles = []
  const done = new Set()
  const path = []

  function visit(key) {
    const start = path.indexOf(key)
    if (start >= 0) {
      circles.push([...path.slice(start), key].map((name) => manifest[name].file))
      return
    }
    if (done.has(key)) return
    if (!manifest[key]) throw new Error(`Missing static import ${key} from build manifest`)
    path.push(key)
    for (const imported of manifest[key].imports ?? []) visit(imported)
    path.pop()
    done.add(key)
  }

  for (const key of Object.keys(manifest)) visit(key)
  return circles
}
