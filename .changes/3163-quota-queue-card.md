### perf(dashboard): quota reads only for visible active rows

- Provider cards now read quota through the queue from the helpers slice: only enabled, quota-capable, on-screen rows, two at a time, 60 second cooldown, aborted when a row leaves the screen or the page hides. Split from #3154.
