### Custom provider nodes open their detail panel

- Clicking a custom provider node's card (e.g. a custom embedding under Media Providers) navigated to its detail path, but `App.svelte` resolved the selected provider against the builtin `PROVIDER_CATALOG` only. A custom node id misses there, `selectedMediaCatalogItem` stayed null, and the detail panel never rendered — the click appeared to do nothing (#3017).
- The resolver now falls back to the loaded `providerNodes` and builds the catalog item from the node, so custom nodes open the same detail panel builtins do. The media tabs already keep `providerNodes` loaded.
- `web/e2e/customEmbeddingDetail.test.ts` drives the real flow: seed a custom-embedding node, click its card, assert the detail header renders. It fails on `origin/main` and passes with the fix.
- Closes #3017.
