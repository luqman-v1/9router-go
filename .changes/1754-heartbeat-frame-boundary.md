### fix(proxy): heartbeat never lands inside a half-written SSE frame

Reconciled onto upstream/main (merged #2025) with the PR #1754 branch: residual audit of #2025 (`1741bdbfd`) on `upstream/main`: the
Responses keep-alive identity was read only from whole `data:` lines, but
the heartbeat itself could still be emitted between frame halves — after a
complete `data:` line and before its blank terminator, or mid-line when a
caller split one frame across `Write` calls. The spliced bytes corrupt the
real event (`"id":"respevent: response.in_progress...`), dispatch it under
the keep-alive's identity, and make the client observe the keep-alive's
repeated `sequence_number` before the real event carrying that number
arrives. `HeartbeatWriter` now tracks a constant-size frame-boundary state
(`currentLineHasContent`, `pendingCR`, `frameComplete`) over the accepted
prefix of every `Write` and emits a heartbeat only at a blank LF or CRLF
line; a trailing CR is held pending until the next byte proves CRLF vs
another byte, so a CRLF blank line is never split either. A lone CR defers
the boundary until the next byte arrives — deferral, never injection; every
producer here ends lines with LF (`formatSSE`) or CRLF, so no heartbeat is
lost in practice. Short writes scan only the accepted prefix `b[:n]` and
return the downstream `(n, err)` untouched. Client bytes are forwarded
verbatim; no output is buffered and no new allocation is added on the hot
path. The reconciled branch also carries the PR #1754 id-stable contract from `6706296de`: comment frame before any real identity (no synthetic id for openai-node), `sequence_number` past the highest observed event, and one writer per lane (outer writer dropped in `passthroughResponses`, Claude-upstream chat lane keeps the comment frame). Only the emission point moves to frame boundaries.

Contract change: `TestResponsesKeepAlive_SplitFrameIsNeverHalfRead`
previously asserted a synthetic keep-alive was emitted while a frame was
half-written; that behavior is the bug, so the test now asserts the client
sees exactly the first half until the terminator lands. New
`TestHeartbeatWriterDoesNotInjectInsideSSEFrame` at the public
`HeartbeatWriter` boundary covers LF and CRLF splits before the blank
terminator. Both fail on the pre-fix `sse.go` (base splices
`respevent: response.in_progress` into the data line) and pass after.

Verification (offline lanes only; the full `go test -race ./internal/proxy/...`
lane is unsafe here — executor tests make live requests to `api3.qoder.sh` /
`api3.zed.dev` and timed out at 10m; do not rerun it):

```
go vet ./internal/proxy/...                                        # ok (VET-OK)
go test -race ./internal/proxy/ -count=1                           # ok 26.341s
go test -race ./internal/proxy/ -run 'HeartbeatWriter|ResponsesKeepAlive' -count=1  # ok
go test ./internal/proxy/executor/ -run '^TestForwardQoder_UnknownModelNamesTheModel$' -count=1
  # base 056e056f0: ok 0.606s; fix branch: FAIL 30.053s once (live api3.qoder.sh
  # context deadline), then ok 4.320s and ok 0.347s — network flake, executor
  # tree byte-identical to base (git diff empty)
git merge-tree --write-tree fab2f7ba2 HEAD                        # clean, f1d162f5
```
