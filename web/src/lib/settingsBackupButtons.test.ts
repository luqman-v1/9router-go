/**
 * Every button must do something. The Runtime Storage card carried two
 * "Download Backup" / "Import Backup" buttons with no onclick, no disabled
 * state and no handler anywhere in the component — a silent no-op on the card
 * that manages the SQLite database. No backup endpoint is reachable from this
 * component (the live settings page wires its own backup flow), so per issue
 * #2847 the buttons are deleted, not stubbed.
 *
 * The rule here is mechanical and file-scoped: in SettingsView.svelte, every
 * `<button` opening tag must declare `onclick` or be a form-submit. A source
 * check because the component is currently not rendered by any route, so no
 * browser test can reach it.
 */

import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, it } from 'bun:test'

const SOURCE = readFileSync(
  join(import.meta.dirname, '..', 'components', 'SettingsView.svelte'),
  'utf8',
)

/** Opening tags of every <button>, tolerant of `>` inside {expressions}. */
function buttonTags(source: string): string[] {
  const tags: string[] = []
  for (const match of source.matchAll(/<button\b/g)) {
    let i = match.index + '<button'.length
    let depth = 0
    let quote = ''
    while (i < source.length) {
      const ch = source[i]
      if (quote) {
        if (ch === quote) quote = ''
      } else if (ch === '"' || ch === "'") {
        quote = ch
      } else if (ch === '{') {
        depth++
      } else if (ch === '}') {
        depth--
      } else if (ch === '>' && depth === 0) {
        break
      }
      i++
    }
    tags.push(source.slice(match.index, i + 1))
  }
  return tags
}

describe('SettingsView buttons all have handlers', () => {
  it('leaves no button without onclick or type="submit"', () => {
    const dead = buttonTags(SOURCE).filter(
      (tag) => !/onclick=/.test(tag) && !/type="submit"/.test(tag),
    )
    expect(dead).toEqual([])
  })
})
