### refactor(sitegen): split the wiki page helpers out of wiki.go

`tools/sitegen/wiki.go` was 595 LOC and held the generation driver next to the per-page helpers: wiki-page detection, image sizing, table wrapping, output paths, frontmatter splitting, version comparison, and first-heading extraction. The helpers are pure functions of a path or a document string.

| File | LOC | Domain |
|---|---:|---|
| `wiki.go` | 368 | generation driver, page rendering, search index |
| `wiki_page.go` | 227 | per-page helpers: detection, image size, tables, paths, frontmatter, versions, headings |

The block moved verbatim (byte-identical to the original lines) within the same `main` package, so no caller changed and the sitegen tests run unedited. Only the imports each side needs were adjusted.

Verification:

```
go build ./tools/sitegen/
go vet ./tools/sitegen/
go test ./tools/sitegen/ -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./tools/sitegen/   # 0 issues
go test ./... -count=1              # full suite
```

Refs #1516
