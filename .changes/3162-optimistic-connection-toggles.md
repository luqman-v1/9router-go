### perf(dashboard): optimistic connection toggles

- Single, provider-wide and overview switches now update rows immediately through the connection-updates helper, write only rows whose state differs (at most four at a time), roll failures back per row, and no longer reload unrelated lists. Split from #3154; builds on the helpers slice.
