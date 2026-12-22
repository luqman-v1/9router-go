### Docker Compose token-saver filter

- New JSON filter `docker-compose` (`internal/tokensaver/filters/docker-compose.json`): compresses `docker compose` / `docker-compose` output — creation/progress noise drops, container states and the running summary survive, errors are preserved. Zero Go code, catalog-visible, with inline tests.
- Dashboard filter-catalog count pin 68 → 69.
- Also ships `internal/integration/probe2789_toolcalls_test.go`: pins tool-call survival through a combo on BOTH client lanes (OpenAI `tool_calls` and Claude `tool_use`), the evidence test for #2789 (not reproducible on current main).
