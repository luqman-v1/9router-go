### refactor(translator): split the Kiro content helpers out of kiro.go

`internal/translator/kiro.go` was 648 LOC and held the request envelope builder next to the per-message content helpers: flattening user content into text, images and tool results, assistant text and tool uses, tool input parsing, image blocks, model-id stamping, consecutive-user merging, and id generation.

| File | LOC | Domain |
|---|---:|---|
| `kiro.go` | 343 | envelope entry points: `OpenAIToKiro`, message conversion, tool pairing repair, synthetic turn |
| `kiro_content.go` | 305 | content helpers: user/assistant flattening, tool input, images, stamping, merge, ids |

The block moved verbatim (byte-identical to the original lines) within the same `translator` package, so no caller changed and the existing Kiro tests run unedited. Only the imports each side needs were adjusted.

Verification:

```
go build ./internal/translator/
go vet ./internal/translator/
go test ./internal/translator/ -run 'Kiro' -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/translator/   # 0 issues
go test ./... -count=1                                # full suite
```

Refs #1516
