### fix(web): render jailbreak preset previews through the hardened renderer

- The jailbreak preset modal rendered its markdown preview with the raw `marked` export and `{@html}`. Presets are untrusted third-party content — imported from operator-entered URLs, uploaded files and git auto-sync — so a synced preset carrying `<img src=x onerror=…>` executed in the dashboard origin, where the admin session cookie lives.
- The preview now renders through `renderMarkdown` (`web/src/lib/markdown.ts`), which escapes raw HTML to text and drops non-http(s)/mailto URL schemes, so an onerror payload renders inert and a `javascript:` link keeps its text without a target.
