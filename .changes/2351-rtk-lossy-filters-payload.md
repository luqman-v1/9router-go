### fix(rtk): stop lossy filters from dropping content the model needs

- RTK normalize no longer collapses CRLF tool output to empty lines; trailing `\r` is a line ending, not a progress redraw.
- Sub-floor text (< 400 chars) is no longer rewritten by the normalize stage, and per-line trailing whitespace is trimmed.
- The normalized base survives when no filter fires (or a filter saves nothing), so known-tool output actually gets normalized; unknown-tool output passes through untouched.
- Timestamped logs and stack traces are left verbatim on content-only matching (docker-logs / error-stacktrace join the disabled content filters); real `docker logs` commands still compress.
- go test -json summaries drop passing-test output, keep every failed-test line verbatim, and count test-level results only.
- No compression-ratio target changed for correctly-matched categories.
