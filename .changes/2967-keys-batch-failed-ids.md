### Fixed keys batch retry after partial failure

- `runBatch` and `bulkDeleteApiKeys` now keep failed key **ids** in the batch selection and pass display **labels** only to the failure message (`KeyOutcome.failedIds` / `KeyOutcome.failedLabels`). Previously a partially-failed batch wrote key names into the selection, so the batch bar counted unticked rows and a retry sent names where the API expects ids and 404'd.
- Verified with a RED→GREEN extension of `components/keys/tableActions.test.ts`: the helper exposes failed ids `['id2']` while the summary still reads the label; `bun run check:svelte` stayed at 0 errors and `bun test src scripts` passed 1290/1290.
