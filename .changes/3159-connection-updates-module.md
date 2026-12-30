### perf(dashboard): connection update and quota queue helpers

- Adds the tested `connectionUpdates` helpers from #3154: optimistic toggles with rollback and stale-poll merging, group switches capped at four writes, and a quota queue limited to visible active rows. Wiring follows in later slices.
