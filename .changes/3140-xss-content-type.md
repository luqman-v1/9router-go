### fix(proxy): set a safe default Content-Type at every response writer

- The pass-through `http.ResponseWriter` wrappers (SSE/heartbeat copiers, peeker, masking restore, combo writers, media forward, idempotency recorder, opencode bridge, toolname restorer) now set `text/plain; charset=utf-8` (or `http.DetectContentType` in media forward) when the response carries no `Content-Type` before its first write, so Go cannot sniff HTML out of a forwarded body. Clears all 20 `go/reflected-xss` CodeQL alerts.
