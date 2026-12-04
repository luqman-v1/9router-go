### refactor(translator): split the Antigravity translator by cloak, prompts, models, request, image and decloak

`internal/translator/antigravity.go` was 1466 LOC and the package already keeps
Antigravity prompt rewrites in their own file (`antigravity_prompt_rewrites.go`),
so this continues that layout:

| File | LOC | Domain |
|---|---:|---|
| `antigravity.go` | 232 | Token ceilings, `AntigravityDefaultSystem`, `antigravityRequestBlacklist`, `AntigravityRequest`, the decoy tool tables, `CloakAntigravityRequest`, `UncloakToolName` |
| `antigravity_prompts.go` | 290 | Brand/identity rewriting: `competitivePromptBlacklist`, the Claude/Antigravity identity sentences, the harness regex table, `normalizeHarnessMarkers`, `normalizeHarnessBrandMarkers`, the four `rewrite*Brand` helpers, `rewriteBrandingText`, `StripCompetitivePrompts` |
| `antigravity_models.go` | 300 | Model resolution: `AntigravityModelSynonyms`, `NormalizeAntigravityModel`, `antigravityUpstreamModelIDs`, `AntigravityUpstreamModel`, `AntigravityEffortTier`, `antigravityNormalizeTier`, `antigravityToFloat`, `AntigravityTieredModel` |
| `antigravity_request.go` | 390 | Request construction: session-id/UUID helpers, `isHydrogenModel`, `antigravityCanonicalThinkingLevel`, `hardenAntigravityRequest`, the thought-signature strippers/replacers, `fixAntigravityContents`, `ensureAntigravityIdentity`, `WrapForAntigravity` |
| `antigravity_image.go` | 257 | `UnwrapAntigravityResponse`, `MoveSystemInstructionToContents` + its helpers, `IsAntigravityImageModel`, `gcd`, `ParseImageConfig`, `WrapAntigravityImageRequest`, `FormatAntigravityImageResponse` |
| `antigravity_decloak.go` | 83 | `decloakContentBlockStart`, `DecloakStreamChunk`, `DecloakClaudeStreamEvent` |

No behavior, signature, prompt text, regex or model-table change. Declaration
set 63→63; the non-blank line multiset is identical apart from the five extra
`package`/`import` headers.

The prompt-rewrite block moves as contiguous units with the regex table it
consumes: a rewrite that lost its regex would silently stop sanitising, so the
two stay in one file rather than being separated by "kind".

Refs #1516
