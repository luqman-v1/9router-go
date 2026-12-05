### refactor(dashboard): split the jailbreak import transport and HTTP handlers from the import loop

`internal/handlers/dashboard/jailbreak_import.go` was 924 LOC after #1862. The
remaining file mixed the importer's own loop with the GitHub I/O primitives it
calls and the two HTTP entry points:

| File | LOC | Domain |
|---|---:|---|
| `jailbreak_import.go` | 486 | The importer itself: `jailbreakImporter`, `newJailbreakImporter`, the **SSRF guard it installs** (`checkRedirect`, `dialControl`, `jailbreakImportPublicIP`, `validateJailbreakImportURL`, `isGithubHost`, `sameHost`, `normalizedPort`), `importPresets`, `importURL`, `importSource`, `collectFiles`, `treeHasSubtree`, `restrictToSubtree`, `jailbreakImportCandidate`, `importOne`, `importJailbreakDocument` |
| `jailbreak_import_transport.go` | 277 | GitHub primitives: the ETag cache (`githubETagCacheMax`, `githubETagEntry`, `cacheGet`/`cachePut`/`CacheStats`), the extension list, `errJailbreakEmptyPrompt`, `rawURL`, `escapeGithubSegments`, `githubTreeResponse`, `defaultBranch`, `tree`, `getJSON`, `fetchText`, `fetchBytes` |
| `jailbreak_import_handlers.go` | 208 | `jailbreakClaimedStems`, `jailbreakFileStem`, `jailbreakImportKeywords`, `normalizeJailbreakStem`, `jailbreakKnownKinds`, `jailbreakImportKind`, `HandleImportJailbreak`, `uploadOverheadBytes`, `HandleUploadJailbreakPreset` |

No behavior, URL, cache size, or keyword rule changed. Declaration set 47→47;
the non-blank line multiset is identical apart from the two extra
`package`/`import` headers.

**The SSRF guard stays with the client that installs it.** `newJailbreakImporter`
builds a `*http.Client` and wires `checkRedirect` and `dialControl` onto it;
those two functions and the predicates they consult remain in the same file.
Moving the guard to a "security" file would let a later edit change the client
in one file while the predicate it depends on lives in another — the failure
mode that produced the original vulnerability is exactly that separation.

Refs #1516
