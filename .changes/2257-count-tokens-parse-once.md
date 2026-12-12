### perf(chat): parse Anthropic count_tokens bodies once

- `estimateAnthropicTokens` now unmarshals the request once instead of three times.
- Added output-pin tests for system string/array, tool-result history, tools, empty, and invalid bodies.
- Added a count_tokens benchmark over a realistic 13 KB fixture.
- Measured on this host: 197563 ns/op and 977 allocs/op before, 114632 ns/op and 549 allocs/op after.