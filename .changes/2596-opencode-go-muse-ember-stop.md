### fix(opencode-go): omit stop for Muse Ember 1.1 Free

- Upstream parity decolua/9router@0ebbb1b9: the OpenCode Go upstream answers HTTP 400 ("Responses does not support stop sequences") when a `muse-ember-1.1-free` request carries `stop`, so the field is now omitted for that model id and its reasoning-suffix form.
- The go responses lane forwarded `stop` verbatim from a Responses-shaped client body; `normalizeMuseSparkResponsesBody` now drops it beside the lane's other per-model normalizations, covering the paid, free and zen routes. Every other opencode-go model keeps `stop` exactly as sent.
- Verified by `TestForwardOpencodeGo_MuseEmberOmitsStop` (red on base with the upstream 400, green after); full `go test ./internal/proxy/executor/` and `gofmt -l internal/proxy/executor/` clean.