### fix(deepseek): emit trailing citations after streaming content instead of slicing combined text

- Slice only the monotonically append-only `accumulator.content.String()` buffer inside `deepSeekStreamToClient` with a bounds guard, instead of slicing `accumulator.contentText()[contentSent:]` while mutable search citations are still arriving or shrinking via `BATCH` patches.
- Flush any remaining non-DSML trailing prose character when `scrubber.depth == 0` and emit `accumulator.citations()` once after scanning completes.
- Add `deepseek_web_citations_stream_test.go` covering mid-stream citations arriving before/between prose fragments and shrinking `BATCH` citation updates.
