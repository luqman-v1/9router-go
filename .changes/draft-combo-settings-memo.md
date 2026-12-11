### perf(combo): read the settings row once per request on the combo path

- One combo request now pays a single `settings` row read instead of nine: combo budget, routing, timeout, fallback, weights, smart router, capacity adapter and combo lookups (`GetComboByNameForRequest`/`GetComboByIdForRequest`) all share the per-request settings holder.
- Regression: `TestRequestReadsComboSettingsRowOncePerRequest` fails on base (9 reads), passes after (1 read).
