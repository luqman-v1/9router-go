### AutoClaw: bound a stalled upstream so large-prompt turns end instead of hanging

AutoClaw is SSE-only upstream, so both the streaming lane and the non-stream
lane (which folds the SSE into one JSON body) read an event stream. Neither read
had a watchdog in this executor: once the upstream sent `200` headers it could
go silent for the whole prompt prefill and the request blocked indefinitely,
which a client saw as "no response" on large inputs until it gave up on its own.

- Install the shared `proxy.NewStallReaderWithContext` on both reads, using the
  same provider/config stall budget every other streaming lane uses
  (`ProviderConfig.ResolveStallTimeout` → `STREAM_STALL_TIMEOUT_MS`, default
  6m). Each received chunk resets the timer, so a stream that keeps producing
  tokens is never cut short; only a genuinely silent upstream is closed.
- A stream that stalls now returns a readable error (`proxy.ErrStreamStall`)
  that gets logged, instead of a bare hang with no usage row.
- Add `TestAutoclawExecutorNonStreamStalledUpstreamDoesNotHang`: the fake
  upstream sends a chunk then goes silent with a 150ms stall budget. On the
  previous code the test blocks until the test timeout; with the fix it returns
  `ErrStreamStall` in ~0.2s.
