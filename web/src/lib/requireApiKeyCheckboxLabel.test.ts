/**
 * Issue #2848: the checkbox beside "Require Login" binds `formData.requireApiKey`
 * — the field that governs /v1 Bearer enforcement — so the visible label and the
 * field it writes disagreed by construction. The fix renames the label to
 * "Require API Key" and wraps checkbox + label in a real `<label>` so the
 * checkbox's accessible name names the field it actually flips.
 *
 * The accessible name is checked here at the source level: the `<input
 * type="checkbox">` that writes `requireApiKey` must sit inside a `<label>`
 * whose text is "Require API Key". Source-level because this component is
 * currently not rendered by any route (the live settings page carries its own,
 * correctly-bound "Require a password" toggle), so no browser test can reach
 * it; keeping the file self-consistent still prevents the wrong label from
 * being revived with the component.
 */

import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, it } from 'bun:test'

const SOURCE = readFileSync(
  join(import.meta.dirname, '..', 'components', 'SettingsView.svelte'),
  'utf8',
)

describe('requireApiKey checkbox is labelled by the field it writes', () => {
  it('labels the requireApiKey checkbox "Require API Key"', () => {
    // The checkbox that writes requireApiKey.
    const input = SOURCE.match(/<input\b[^>]*requireApiKey[^>]*>/)
    expect(input).toBeTruthy()
    const tag = input![0]
    expect(tag).toContain('type="checkbox"')

    // Accessible name: the input must sit inside a <label> element whose text
    // names the field it flips.
    const before = SOURCE.slice(0, SOURCE.indexOf(tag))
    const labelOpen = before.lastIndexOf('<label')
    const labelClose = before.lastIndexOf('</label>')
    expect(labelOpen, 'requireApiKey checkbox is not wrapped in a <label>').toBeGreaterThan(
      labelClose,
    )
    const label = SOURCE.slice(labelOpen, SOURCE.indexOf('</label>', labelOpen))
    expect(label).toContain('Require API Key')
    expect(label).not.toContain('Require Login')
  })
})
