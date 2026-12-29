### perf(dashboard): bulk-add planner and batched save helper

- Auto-naming imported keys no longer rescans existing names for every line, and the tested `saveBulkConnections` helper from #3154 sends ordered batches of 100 with honest partial, unconfirmed and not-sent counts. It omits `priority` so imported rows get sequential slots. Dialog wiring follows in a later slice.
