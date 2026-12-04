### Features

- **The Models page is a two-pane layout: a publisher rail beside the models of the publisher you opened** (dashboard): the page used to stack one open group per provider, so its height grew with the catalogue — an install with eight connections rendered 91 model rows and a canvas 3 103 px tall on a 836 px viewport (measured in Chromium against the real gateway). The rail scrolls on its own, the canvas stays at viewport height, and the models of one publisher are the only thing on screen. Measured after: the canvas overflow is 0 px and the DOM holds 476 nodes instead of 730, with 23 rows mounted instead of 91.
- **Each model row now carries what an operator picks a model by** — the context window, and icons for image input, reasoning and free tier. The capabilities come from the existing `GET /api/models/caps` endpoint, fetched once per publisher when the publisher is opened and cached for the session; no new backend endpoint and no request per model.
- **The model list is paged at 30 rows** (the same rule the "Import from /models" preview already uses), so a publisher with 72 models does not draw 72 rows.
- **The publisher rail carries the counts** — how many models a publisher publishes, how many are switched off, and whether its connection is live — so the operator knows what a publisher holds before opening it. A search dims the publishers that hold no match instead of removing them, and clearing the search brings the whole catalogue back to full weight.
- **The bulk-hide confirmation is the dashboard's own modal** rather than the browser's native `confirm()`, and the search field takes `/` from anywhere on the page.

### Verification

- `web/e2e/modelsVisibility.test.ts` drives the real gateway binary in Chromium (AGENTS.md §6.H). The five cases fail on the base commit and pass with the change: the toggle contract (`/v1/models` stops publishing a hidden model and restores it after a reload), the publisher-header and toolbar bulk actions, the canvas no longer overflowing, the search narrowing the pane while the rail keeps every publisher visible, and a publisher with no model saying so rather than showing another publisher's rows.
- `bun test src scripts` (1 175 cases) and `go test ./web/...` are green; `make vet-svelte` reports 0 unresolved identifiers against the pinned baseline.
- Bundle: 1 744.25 kB raw / 451.28 kB gzip, against 1 735.68 kB / 448.96 kB on the base — +8.6 kB raw for the three new components. No new runtime dependency.
- No backend, API or schema change; the page writes the same `disabledModels` rows it wrote before.
