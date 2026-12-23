### Prompt-cache HashRequest scratch pooling

- `HashRequest` allocated 5 times per call (a decode target whose `jsontext.Value` copies the whole messages array, a fresh sha256 digest, and per-segment byte slices). It now takes that scratch from a `sync.Pool`: 2 allocs, 128 B/op steady-state, and the messages bytes are never copied at all.
- Before/after (n=5, taskset 4 cores): small 1.61ms->1.31ms (-18.6%, non-overlapping), typical 5.34ms->3.39ms (-36.4%, non-overlapping), long 129.7ms->77.1ms (-40.5%, non-overlapping). Long-context bodies hash at ~920 MB/s.
- Client-controlled buffers (model, steer, namespace, prompt) are released on return when they exceed 256 KiB, so the pool cannot retain unbounded memory (§4.G).
- Parity: 33-case corpus (ok/key pairs) byte-identical before/after, including empty/null/whitespace/duplicate-key/invalid-UTF-8 shapes; `go test -race ./internal/promptcache/` clean.
