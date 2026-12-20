### fix(proxy): keep the Bedrock response body alive after ForwardBedrock returns

- `bedrockConnectTimeout` no longer aborts the response body the moment `ForwardBedrock` returns: the timeout's cancel now rides the body's `Close`, so the executor can stream the response after the forward has returned (#2811).
- Before, any Bedrock body that was not fully buffered in a single write lost everything after the first chunk with `context canceled`.
