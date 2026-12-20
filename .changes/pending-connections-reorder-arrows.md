### fix(connections): priority arrows act on the visible status tab, not the full pool

- `swapPriority` in `web/src/components/connections/ProviderConnectionsCard.svelte` indexed the unfiltered `providerConnections` while the rows rendered came from the filtered `tabConnections`, so any hidden error/banned row between active ones shifted the indices and an arrow swapped a different connection than the clicked one.
- It now acts on the tab's rows via a `neighbor()` helper (`web/src/components/connections/reorder.ts`), and the first/last-row boundaries use the tab length instead of the unfiltered length.
- The server-side atomic reorder endpoint `/api/connections/{id}/reorder` is unchanged; the fix sends the clicked connection id and does no client-side priority PUTs.
- Regression coverage: `reorder.test.ts` (interleaved active/error/banned rows, boundaries) and `web/e2e/connectionReorder.test.ts` (drives the real chevrons through a local 500 stub to make an error row without live credentials).
- The "before" state fails these assertions: the old code swapped the hidden error row instead of the visible predecessor.