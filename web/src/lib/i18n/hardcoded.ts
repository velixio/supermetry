import ts from 'typescript'

/** Attributes whose string value is read by people, so it belongs in a message catalogue. */
const textAttributes = new Set(['placeholder', 'title', 'aria-label', 'aria-description', 'alt', 'label', 'description', 'tip', 'tipLabel', 'emptyText', 'heading', 'subtitle'])

/** True for text a person reads: at least one word of two letters or more. Symbols, numbers and lone letters are not. */
export function isProse(text: string): boolean {
  return /\p{L}{2,}/u.test(text)
}

export type HardcodedText = { line: number; text: string }

/**
 * Finds interface text written directly in a component: JSX text and the string value of text attributes.
 * Text read from a message catalogue is an expression, not a literal, so it is never reported.
 */
export function findHardcodedText(fileName: string, source: string): HardcodedText[] {
  const file = ts.createSourceFile(fileName, source, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX)
  const found: HardcodedText[] = []
  const report = (node: ts.Node, text: string) => {
    const clean = text.replace(/\s+/g, ' ').trim()
    if (isProse(clean)) found.push({ line: file.getLineAndCharacterOfPosition(node.getStart(file)).line + 1, text: clean })
  }
  const visit = (node: ts.Node) => {
    if (ts.isJsxText(node)) report(node, node.text)
    else if (ts.isJsxAttribute(node) && textAttributes.has(node.name.getText(file)) && node.initializer) {
      const value = ts.isJsxExpression(node.initializer) ? node.initializer.expression : node.initializer
      if (value && (ts.isStringLiteral(value) || ts.isNoSubstitutionTemplateLiteral(value))) report(node, value.text)
    }
    ts.forEachChild(node, visit)
  }
  visit(file)
  return found
}
