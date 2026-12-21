import { describe, expect, test } from 'bun:test'

import { escapeHtml, renderMarkdown, safeUrl } from './markdown'

describe('escapeHtml', () => {
  test('escapes the characters that would otherwise open a tag or attribute', () => {
    expect(escapeHtml('<a href="x">&\'</a>')).toBe('&lt;a href=&quot;x&quot;&gt;&amp;&#39;&lt;/a&gt;')
  })
})

describe('safeUrl', () => {
  test('keeps the schemes a link is allowed to carry', () => {
    expect(safeUrl('https://example.com/a')).toBe('https://example.com/a')
    expect(safeUrl('http://example.com/a')).toBe('http://example.com/a')
    expect(safeUrl('mailto:someone@example.com')).toBe('mailto:someone@example.com')
  })

  test('keeps a relative path, a rooted path and a fragment', () => {
    expect(safeUrl('docs/page.md')).toBe('docs/page.md')
    expect(safeUrl('./docs/page.md')).toBe('./docs/page.md')
    expect(safeUrl('/dashboard/playground')).toBe('/dashboard/playground')
    expect(safeUrl('#section')).toBe('#section')
  })

  test('drops a URL whose scheme is not http, https or mailto', () => {
    expect(safeUrl('javascript:alert(1)')).toBeNull()
    expect(safeUrl('JaVaScRiPt:alert(1)')).toBeNull()
    expect(safeUrl('data:text/html,<script>alert(1)</script>')).toBeNull()
    expect(safeUrl('vbscript:msgbox(1)')).toBeNull()
  })

  test('drops a script URL whose scheme is broken by a control character', () => {
    // A browser ignores the tab, so `java\tscript:` is a script URL.
    expect(safeUrl('java\tscript:alert(1)')).toBeNull()
    expect(safeUrl('java\nscript:alert(1)')).toBeNull()
  })

  test('drops a protocol-relative URL, which names another origin', () => {
    expect(safeUrl('//evil.example.com/x')).toBeNull()
  })

  test('drops an empty URL', () => {
    expect(safeUrl('')).toBeNull()
    expect(safeUrl('   ')).toBeNull()
  })
})

describe('renderMarkdown', () => {
  test('renders bold, italic and inline code as markup', () => {
    const html = renderMarkdown('**bold** and *italic* and `code`')
    expect(html).toContain('<strong>bold</strong>')
    expect(html).toContain('<em>italic</em>')
    expect(html).toContain('<code>code</code>')
  })

  test('renders a list and a heading', () => {
    const html = renderMarkdown('## Title\n\n- one\n- two')
    expect(html).toContain('<h2>Title</h2>')
    expect(html).toContain('<li>one</li>')
  })

  test('escapes raw HTML instead of running it', () => {
    const html = renderMarkdown('<img src=x onerror="alert(1)">')
    expect(html).not.toContain('<img')
    expect(html).toContain('&lt;img')
  })

  test('escapes an inline script tag', () => {
    const html = renderMarkdown('before <script>alert(1)</script> after')
    expect(html).not.toContain('<script>')
    expect(html).toContain('&lt;script&gt;')
  })

  test('drops a javascript: link but keeps its text', () => {
    const html = renderMarkdown('[click me](javascript:alert(1))')
    expect(html).not.toContain('javascript:')
    expect(html).toContain('click me')
  })

  test('keeps an ordinary link and marks it as an external target', () => {
    const html = renderMarkdown('[docs](https://example.com/docs)')
    expect(html).toContain('href="https://example.com/docs"')
    expect(html).toContain('rel="noopener noreferrer"')
  })

  test('does not embed a data: image', () => {
    const html = renderMarkdown('![alt](data:image/svg+xml;base64,PHN2Zz48L3N2Zz4=)')
    expect(html).not.toContain('<img')
    expect(html).toContain('alt')
  })

  test('embeds an http image', () => {
    const html = renderMarkdown('![alt](https://example.com/a.png)')
    expect(html).toContain('<img src="https://example.com/a.png"')
    expect(html).toContain('alt="alt"')
  })

  test('leaves plain text alone', () => {
    const html = renderMarkdown('just words')
    expect(html).toContain('just words')
  })

  test('hardens a changelog-shaped input carrying raw HTML and a script link', () => {
    const html = renderMarkdown('<img src=x onerror=alert(1)>\n\n[x](javascript:alert(1))')
    expect(html).not.toContain('<img')
    expect(html).not.toContain('javascript:')
    expect(html).not.toContain('<a')
    expect(html).toContain('&lt;img')
    expect(html).toContain('<p>x</p>')
  })
})
