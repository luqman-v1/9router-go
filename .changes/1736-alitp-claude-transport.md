### Added

- `alitp-intl` (Alibaba Token Plan) now serves the Claude Messages wire on the endpoint the provider publishes for it (`https://token-plan.ap-southeast-1.maas.aliyuncs.com/apps/anthropic/v1/messages`), so a `/v1/messages` request keeps the caller's Claude body end to end instead of being converted to Chat Completions and back. The OpenAI lane (`/compatible-mode/v1/chat/completions`) is unchanged: same URL, same `Authorization: Bearer` header, and no `anthropic-version` on the wire.
- `providers.ProviderConfig.ClaudeMessagesURL` declares that second endpoint, and `providers.AnthropicAPIVersion` names the version header the lane requires. Selection is per request and provider-local: the endpoint the caller reached decides the lane, so nothing in the registry changes shape and no sibling Alibaba provider (`qwencloud`, `alicode*`, `alims-intl`) gains a lane it does not publish.

### Why

- Upstream decolua/9router declares both endpoints in `open-sse/providers/registry/alitp-intl.js` (`transports[]`, added by merged commit `dbe446d05ff2c4b5221dba2685c7545121346a01`) and picks the one matching the client's source format in `resolveTransport` (`open-sse/services/provider.js`). Go read only the OpenAI endpoint, so the Claude lane was unreachable.

### Verification

- `go test ./internal/handlers/chat/ ./internal/providers/`, `go test -race ./internal/handlers/chat/ -run 'Alitp|Claude|Combo'`, `go vet`, `gofmt`.
- New `internal/handlers/chat/alitp_claude_transport_test.go` drives both lanes against a fake upstream: the Messages lane dials `/apps/anthropic/v1/messages` with `Authorization: Bearer` and `anthropic-version: 2023-06-01` and a Claude-shaped body (top-level `system`, no OpenAI-only keys); the Chat lane still dials `/compatible-mode/v1/chat/completions` with no version header. It also pins `KnownProviders["alitp-intl"].Format == ""`, that `qwencloud` declares no Claude endpoint, and the effective catalog window for `qwen4-max` (`GetCapabilitiesDetailForModel` → 1000000/393216).
