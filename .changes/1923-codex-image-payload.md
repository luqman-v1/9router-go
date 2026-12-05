### refactor(media): split the Codex image payload builders from the connection loop

`internal/handlers/media/codex_image.go` was 631 LOC in two halves that share
nothing but package-level types:

| File | LOC | Domain |
|---|---:|---|
| `codex_image.go` | 382 | `handleCodexImage`, the per-connection retry loop, upstream error mapping, usage accounting, response writing |
| `codex_image_payload.go` | 248 | `codexImageModels`, refs/data-URL/content building, `codexImageBody`, the native-edit body and its scope rules, usage decoding |

The builders touch no handler, no client and no connection: given a request
struct and a model name they return bytes. That is a different problem from the
retry loop, and the split is measured rather than assumed — searching for
`h.`, `http.` and `MediaHandler` in the builder range returns zero hits.

The preamble (constants, `codexImageRequest`, `codexImageUsage`,
`codexToolImageModels`) stays in `codex_image.go`: both halves use those types,
and this is a same-package split so no import is needed.

### Zero code changes

Module-level parity: 22 functions before, 22 after (10 + 12), none missing,
none duplicated.

Whitespace-normalised multiset over the original against both new files reports
**nothing removed** and only the new file's eight comment lines added. Every
statement in the moved block is byte-identical to its previous text.

Two imports left `codex_image.go` with the builders: `github.com/google/uuid`
and `github.com/samber/lo` were reachable only from the moved code.

### Verification

```
go build ./internal/handlers/media/                    # ok
golangci-lint --new-from-rev=origin/main               # 0 issues
go test ./internal/handlers/media/                     # ok 14.3s
```

Refs #1516
