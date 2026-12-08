### refactor(db): split the keyword matcher out of jailbreak_keywords.go

`internal/db/jailbreak_keywords.go` was 731 LOC and held two layers: the stored keyword shape with its normalisation, and the compiled matcher a request runs against a model id. The matcher is self-contained: a rule type, its constructor, and the word-boundary helpers, with no database access.

| File | LOC | Domain |
|---|---:|---|
| `jailbreak_keywords.go` | 658 | stored keyword shape, normalisation, ruleset build, resolve/explain, excludes |
| `jailbreak_keyword_rules.go` | 83 | compiled matcher: rule type, constructor, match modes, word boundaries |

The block moved verbatim (byte-identical to the original lines) within the same `db` package, so `repos.go` and `jailbreak_keywords_test.go` kept compiling against the same symbols with no edit.

Verification:

```
go build ./internal/db/
go vet ./internal/db/
go test ./internal/db/ -run 'Jailbreak' -count=1   # ok
golangci-lint run --new-from-rev=origin/main ./internal/db/   # 0 issues
go test ./... -count=1                            # full suite
```

Refs #1516
