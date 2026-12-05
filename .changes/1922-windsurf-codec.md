### refactor(executor): split the Windsurf wire codec from the request path

`internal/proxy/executor/windsurf.go` was 630 LOC holding two things that share
no code: a hand-rolled protobuf encoder and gRPC-web frame reader, and the
`ForwardWindsurf` request path that uses them.

| File | LOC | Domain |
|---|---:|---|
| `windsurf.go` | 284 | `wsModelAliases`, `resolveWsModelID`, `ForwardWindsurf` |
| `windsurf_codec.go` | 347 | varint/tag/field encoding, the `GetChatMessageRequest` builder, the gRPC-web frame reader, `CompletionChunk` decoding, `wsGRPCStatus`, `wsJSONError` |

The codec had to be extracted from two disjoint blocks — lines 99–365 and
553–630 — because `ForwardWindsurf` sat between them. Both blocks are pure byte
manipulation: no `http.Request`, no client, no provider config.

### One behaviour-neutral lint fix, disclosed

`staticcheck` flagged two `QF1003` sites in the moved usage decoder: an
`if/else if/else` chain on `wireType` and a nested `if/else if` on `fieldNum`.
Both became tagged switches.

The `else { break }` arm became `default: return prompt, completion`. That is
the same behaviour — `break` left the loop and the function returned those two
values on the next line — and it is the only non-move delta in the diff.

Multiset comparison of the original against the two new files reports exactly
those six removed lines and the sixteen switch lines that replace them.

### Verification

```
gofmt -l internal/proxy/executor/                      # clean
go build ./internal/proxy/executor/                    # ok
go vet ./internal/proxy/executor/                      # ok
golangci-lint --new-from-rev=origin/main               # 0 issues
go test ./internal/proxy/executor/                     # ok 24.6s
```

Declaration parity: 23 functions before, 23 after (3 in `windsurf.go`, 20 in
`windsurf_codec.go`), none missing, none duplicated.

Refs #1516
