### perf(translator): return early from FitToolNames on tool-free bodies

- `FitToolNames` now returns immediately when a request carries none of the tool-related markers.
- Added a benchmark over a realistic tool-free 12-message body.
- Measured on this host: 38212 ns/op and 97 allocs/op before, 12515 ns/op and 0 allocs/op after.