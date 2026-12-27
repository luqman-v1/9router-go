### fix(usage): size chart/agent-session/grok result slices without the caller's count

- The usage-chart buckets, agent-session page and grok-web media results grow by `append` instead of `make(..., count)` from a request-supplied count. Clears the 5 `go/uncontrolled-allocation-size` CodeQL alerts (#103-#107).
