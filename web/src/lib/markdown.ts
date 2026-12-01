/**
 * Markdown rendering for the dashboard, with the parts a model reply needs
 * and the parts an untrusted reply must not have.
 *
 * The text rendered here comes from a language model through an upstream
 * provider. It is untrusted input on the dashboard's own origin, where the
 * session cookie lives, so two things are not optional:
 *
 *   1. Raw HTML in the source is escaped and shown as text. A model that
 *      answers with `<img src=x onerror=...>` must not be able to run script
 *      in the operator's dashboard.
 *   2. A URL whose scheme is not http(s), mailto or a relative path is
 *      dropped. `[x](javascript:alert(1))` becomes the link text without a
 *      target, so a click cannot execute anything.
 *
 * `marked` itself does neither: it passes HTML through untouched and keeps
 * `javascript:` URLs. Both are handled by the renderer below.
 *
 * The instance is private to this module. The shared `marked` export is
 * configured globally by other components (the changelog and update modals),
 * and changing its options from here would change their output too.
 */

import { Marked } from 'marked'

/** HTML-escapes a string for use in element content and quoted attributes. */
export function escapeHtml(text: string): string {
  return text
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;')
}

/**
 * A relative URL: a fragment, a rooted path, or a path with a `./`/`../`
 * prefix. Protocol-relative URLs (`//host/path`) are not relative — they
 * name another origin — so they are excluded.
 */
const RELATIVE_URL = /^(#|\/(?!\/)|\.\/|\.\.\/)/

/**
 * Control characters, which browsers ignore inside a URL: `java\tscript:x`
 * is a script URL to the browser even though it does not look like one.
 *
 * The characters are matched by code point rather than by a regular
 * expression, because a pattern that spells out control characters trips the
 * `no-control-regex` lint rule and reads as a mistake.
 */
function stripControlChars(text: string): string {
  let out = ''
  for (const char of text) {
    const code = char.codePointAt(0) ?? 0
    if (code < 0x20 || code === 0x7f) continue
    out += char
  }
  return out
}

/**
 * Returns the URL to use, or null when the URL must not be followed.
 */
export function safeUrl(raw: string): string | null {
  const url = stripControlChars(raw).trim()
  if (!url) return null
  if (RELATIVE_URL.test(url)) return url
  // Protocol-relative: `//host/path` names another origin, so it is not a
  // relative URL either.
  if (url.startsWith('//')) return null
  const scheme = /^([a-z][a-z0-9+.-]*):/i.exec(url)
  // No scheme at all: an ordinary relative path such as `docs/page.md`.
  if (!scheme) return url
  const protocol = scheme[1].toLowerCase()
  if (protocol === 'http' || protocol === 'https' || protocol === 'mailto') return url
  return null
}

const renderer = new Marked({
  gfm: true,
  breaks: true,
  renderer: {
    html(token) {
      // Raw HTML in the source is shown, not run.
      return escapeHtml(token.text)
    },
    link(token) {
      const text = this.parser.parseInline(token.tokens)
      const href = safeUrl(token.href)
      if (!href) return text
      return `<a href="${escapeHtml(href)}" target="_blank" rel="noopener noreferrer">${text}</a>`
    },
    image(token) {
      const href = safeUrl(token.href)
      const alt = escapeHtml(token.text)
      // Only a real web image is embedded. A `data:` image can carry script,
      // and a `javascript:` source would execute on load.
      if (!href || !/^https?:\/\//i.test(href)) return alt
      return `<img src="${escapeHtml(href)}" alt="${alt}" loading="lazy" />`
    },
  },
})

/**
 * Renders markdown to HTML that is safe to insert into the dashboard.
 *
 * The result is HTML, not a string to display: the caller inserts it with
 * `{@html}`.
 */
export function renderMarkdown(markdown: string): string {
  return renderer.parse(markdown, { async: false }) as string
}
