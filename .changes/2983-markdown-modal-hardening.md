### fix(web): render the changelog and update modals through the hardened markdown renderer

- `ChangelogModal` and `UpdateModal` now render through `lib/markdown.ts` (`renderMarkdown`: raw HTML escaped, non-http(s)/mailto URLs dropped, `data:` images rejected) instead of the global `marked` instance; the changelog feed falls back to raw.githubusercontent.com and update release notes are copied verbatim from the remote feed, so either becoming hostile could previously run script inside the dashboard origin (#2933).
- `ChangelogModal` no longer reconfigures the shared `marked` singleton via `marked.setOptions`.
