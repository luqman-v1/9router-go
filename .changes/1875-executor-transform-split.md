### refactor(executor): split the request-body transforms by target format

`internal/proxy/executor/transform.go` was 1064 LOC holding four unrelated
transforms. None of them share state, so the split follows the format each one
targets:

| File | LOC | Domain |
|---|---:|---|
| `transform.go` | 250 | Content extraction and shared helpers: `ExtractSimpleText`, `convertUserContent`, `cleanResponsesModel`, `codexUpstreamModel`, `rewriteCodexUpstreamModel`, `maxCallIDLen`, `clampCallID`, `responsesTextFormat`, `isAbsentJSON` |
| `transform_responses.go` | 479 | `buildResponsesBody` — the Chat Completions → Responses conversion, including the already-Responses normalisation path and the Codex unicode-property-escape stripping (`unicodePropertyEscapeRegex`, `HasUnicodePropertyEscape`, `StripCodexUnsupportedPatterns`, `stripCodexNode`) |
| `transform_kimchi.go` | 150 | Kimchi body normalisation: `kimchiTopLevelDrops`, `CleanKimchiBody`, `mergeKimchiSystem`, `KimchiSystemToText`, `stripKimchiMessageArtifacts`, `stripKimchiToolArtifacts`, `stripKimchiReasoningContent` |
| `transform_reasoning.go` | 201 | Reasoning injection and agent isolation: `openAIMessageKeys`, `extractMessageReasoning`, `sanitizeOpenAIMessageKeys`, `normalizeTopLevelReasoning`, the DeepSeek V4 Pro alias table, `reasoningInjectScope` + its constants, `InjectReasoningContent`, `stripAgentIsolationFromArgs` |

`buildResponsesBody` is moved whole rather than cut: it is one function with
twelve shared locals, and splitting it would mean passing all of them through a
signature. At 479 lines it fits the target on its own, and its two phases
(already-Responses normalisation, then Chat→Responses conversion) stay in one
place where the reader can follow the order they run in.

No behavior, signature, or JSON output change. Declaration set 31→31; the
non-blank line multiset is identical apart from the three extra
`package`/`import` headers.

Refs #1516
