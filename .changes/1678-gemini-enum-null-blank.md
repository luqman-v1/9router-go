### Fixed

- **Gemini tool schemas no longer carry `null` or blank `enum` members.** A
  `null` member was stringified to the literal `"null"` and a whitespace-only
  member (`"   "`, `"\t"`) survived verbatim, so both reached Gemini's Schema
  validator, which rejects them with `enum[N]: cannot be empty` and fails the
  whole function-declaration request with `400 INVALID_ARGUMENT`. `cleanEnum` in
  `internal/translator/schema.go` now skips `nil` members and members that are
  empty after `strings.TrimSpace`, and still removes the `enum` key when no
  valid member remains and still sets `type: "string"` when the key survives
  without a declared type. Valid members and the `anyOf`/`oneOf` flatten path
  are unchanged; the flatten path re-runs `cleanEnum`, so an enum re-injected
  from a merged branch is cleaned the same way. The gap was visible only for
  `null` and whitespace members — empty strings were already dropped by PR
  #933.

Verification: `go test ./internal/translator/` passes (8.120s), as do the
caller suites `./internal/handlers/chat/` and `./internal/proxy/...`.
`TestCleanGeminiSchema_StripsNullAndBlankEnumMembers` is the regression guard:
on `origin/main` its mixed case produced `[open null closed    ]` and its
null-only case kept `["null","null"]`; with the fix all five cases pass.
`gofmt -l` and `go vet ./internal/translator/` are clean. Prior art is the
merged sibling gateway CLIProxyAPI `54ed2ba2016642abd897456f48d84b9f0fee6632`
(`internal/util/gemini_schema.go`), not a decolua parity claim.
