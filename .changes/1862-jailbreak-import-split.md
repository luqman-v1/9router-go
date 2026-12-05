### refactor(dashboard): split the jailbreak importer by transport, parsing and handler

`internal/handlers/dashboard/jailbreak_import.go` was 1282 LOC. The seam the
file already had is the transport boundary: the GitHub fetch path with its
SSRF guard is independent of the document/HTML parsing, and both are
independent of the two HTTP handlers.

- `jailbreak_import.go` (926) — the importer itself: `jailbreakImporter`,
  the guarded HTTP client, the ETag cache, GitHub API calls
  (`defaultBranch`, `tree`, `getJSON`, `fetchText`, `fetchBytes`), the import
  pipeline (`importPresets`, `importURL`, `collectFiles`, `importOne`,
  `importJailbreakDocument`, keyword/kind derivation), and both handlers.
- `jailbreak_import_url.go` (279) — target parsing: `jailbreakImportTarget`
  and the GitHub URL/shorthand/web-path/raw-path/API-path parsers, plus
  `validate`, dot-segment rejection, and the result/refusal types.
- `jailbreak_import_html.go` (126) — `htmlToText` and the tag/entity helpers
  it needs.

No behavior or contract change. Declaration set 69→69; the non-blank line
multiset differs only by the extra `package`/`import` headers. The SSRF guard
(`validateJailbreakImportURL`, `jailbreakImportPublicIP`, `dialControl`) stays
with the client that uses it.

Refs #1516
