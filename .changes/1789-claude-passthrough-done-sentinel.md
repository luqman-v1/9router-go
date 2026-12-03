### fix(executor): keep the OpenAI [DONE] sentinel out of a Claude client's stream

**A Messages-compatible upstream leaked `data: [DONE]` to Claude Code.**
`commandcode-goat` answers `/v1/messages` with Anthropic events and then appends
the OpenAI `data: [DONE]` sentinel after `message_stop`. The `ClaudeClient`
passthrough in `handleClaudeMessagesStream` forwarded every frame verbatim, so
Claude Code received a non-JSON, non-Anthropic event and reported "The response
stream was malformed. The response above may be incomplete." The gateway log
showed `status=200` for every one of them.

The passthrough now drops the sentinel. It also tracks `message_stop`: a stream
that ends without one (upstream truncated or aborted mid-turn) now gets an
Anthropic `event: error` frame instead of a silently cut-off body, the same
in-band report the translated paths already send.

Verified: `go test ./internal/proxy/executor/ ./internal/handlers/chat/ -count=1`
green, `go vet ./...` clean, `go test -tags=integration` green. A scan of the
stored `/v1/messages` responses since the previous deploy found 7 of 8
commandcode-goat streams ending in `data: [DONE]` and 1 ending without
`message_stop`.
