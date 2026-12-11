### Claude tool calls with no input, Zed PKCS#1 guard, Firecrawl v2, and new catalogue entries

Ports four merged upstream `decolua/9router` fixes (verified on upstream `master`):

- **Claude→OpenAI stream closes no-input tool calls with `{}`** (upstream `f597cd2d`). A tool that takes no input streams no `input_json_delta`, so the OpenAI stream carried `arguments: ""` and clients that parse the accumulated arguments as JSON rejected it. `content_block_stop` now emits `"{}"` once for such a block. The regression test fails on the pre-fix tree with `arguments = ""`.
- **Zed PKCS#1 v1.5 fallback rejects random bytes** (upstream `25e67940`). A wrong-key decrypt can return empty or short-ASCII garbage instead of throwing; the guard is now "printable ASCII, 16+ characters" instead of only checking for U+FFFD.
- **Firecrawl scrape moved to v2** (upstream `e3b0ec5f`): `https://api.firecrawl.dev/v2/scrape`. The per-provider `formats` gate and the `d[fmt]` response pick have no Go counterpart — the Go web-fetch path is a passthrough.
- **Catalogue**: `glm`/`glm-cn` gain `glm-5.4` (1M context / 128K output, thinking cannot be disabled), `commandcode` gains `zai-org/GLM-5.4` for `/api/models` and the Combo selector, and `nvidia` gains `minimaxai/minimax-m3.1-flash` pinned to the `openai` thinkingFormat (upstream `25ec5b68`, `5cfa866f`, `a7cbf256`). `web/src/lib/models.ts` carries all four.

Verified with `go vet ./...`, `go test ./internal/translator/ ./internal/providers/ ./internal/handlers/oauth/ -count=1`, and `go build ./cmd/9router-go/`.
