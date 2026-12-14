### fix(responses): time out a stalled SSE upstream while buffering JSON

- A non-streaming request whose upstream forces an event stream and then stalls mid-stream now aborts the buffered read after the configured stall timeout and surfaces 502, so combo/fallback rotates instead of hanging the client (#2322).
- The watchdog reuses the existing surface — provider `stallTimeoutMs`, else `STREAM_STALL_TIMEOUT_MS`, else the 6-minute default; genuine silent non-streaming upstreams and streaming requests are untouched.
- A stalled Codex fold no longer serves a truncated answer with a fabricated `finish_reason:"stop"`.
