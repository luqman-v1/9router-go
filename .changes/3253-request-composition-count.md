### feat(chat): count OpenAI request composition on request details (slice 1)
- why: operators could see stored request text but not a structured, text-free summary of roles, tools, and payload sizes for a logged request
- what: adds `requestComposition(body)`, counting messages, characters, and tool-call bytes by role; client tool names are stored only as hashed `tool:<hex>` labels (first call ID wins), capped to the largest 12 buckets with the rest as `<other>`. Not wired into usage recording yet; persistence and prefix fingerprints land in following slices
- how verified: `go test ./internal/handlers/chat -run TestRequestComposition -count=1` (13 tests pass)
