### perf(dashboard): Bulk Add posts batches to the bulk endpoint

- Bulk Add for plain API-key providers now posts up to 100 keys per request with progress and a Stop button; keys are saved enabled and shown as "unverified", with an optional check-each-key path keeping the old validate-then-save behaviour. Split from #3154.
