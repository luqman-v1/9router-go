# 3002 — perf(proxy): reuse sseCopier scratch buffers on the split-read relay path

Every streamed turn paid two heap allocations per upstream read while lines split
across reads (most reads): the pending-join in feed and the terminal-scan window
in observe. Both scratch buffers are consumed synchronously inside feed/observe
before the next read, so two reusable fields on sseCopier replace the per-read
`make(...)` calls. BenchmarkSSECopySplitReads: 18763 -> 14040 allocs/op (-25%),
2335523 -> 1666087 B/op (-29%); relayed bytes unchanged.

Found in a round-2 origin/main audit (c5a0a6ed1).
