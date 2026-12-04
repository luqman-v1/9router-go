### refactor(translator): split the Gemini translator by wire types, request, response and parts

`internal/translator/gemini.go` was 1428 LOC. The package already keeps Gemini
files by topic (`gemini_cli.go`, `gemini_client.go`, `gemini_function_response.go`,
`gemini_safety.go`, `gemini_structured.go`), so this continues that layout:

| File | LOC | Domain |
|---|---:|---|
| `gemini.go` | 232 | Wire types only: `GeminiStreamState`, `GeminiFileData`, `GeminiPart` + its `UnmarshalJSON`, `GeminiFunctionCall`, `DefaultThinkingSignature`, `GeminiFunctionResp`, `GeminiFuncResp` + its `UnmarshalJSON`, `remoteImageMimeType`, `GeminiInlineData`, `GeminiContent`, `GeminiTool`, `GeminiFunctionDecl`, `GeminiRequest`, `GeminiResponse`, `GeminiStreamChunk` |
| `gemini_request.go` | 508 | OpenAI → Gemini: `TranslateOpenAIToGemini`, `TranslateOpenAIToGeminiWithSession`, `isGemini4Model`, `moveFunctionResponsesLast`, `extractThoughtSig`, `geminiCleanToolCallID`, `toolCallIDUniquifier` + methods, `geminiToolCallID` |
| `gemini_response.go` | 361 | Gemini → OpenAI: `TranslateGeminiResponseToOpenAI`, `TranslateGeminiChunkToOpenAI` |
| `gemini_parts.go` | 352 | Content/part helpers: `extractContentString`, `convertContentToGeminiParts`, `geminiToolMediaParts`, `NormalizeGeminiContents`(+`ForModel`), `geminiTerminalUserParts`, `geminiFinishToOpenAI`, `nextToolNameForID`, `isGeminiPartEmpty`, `EnsureOpenAIHydrogenOutputFloor` |

No behavior, wire field, or signature change. Declaration set 39→39.

### Lint on the moved code

Two `staticcheck` findings the baseline hid:

- `QF1003` in `convertContentToGeminiParts`: the `mp3`/`""`/other MIME choice was
  an `if/else if` ladder over one variable; it is now a tagged `switch`. The
  produced values are unchanged — `mp3` → `audio/mpeg`, empty → `audio/wav`,
  otherwise `audio/` + format.
- `QF1012` in `TranslateGeminiChunkToOpenAI`: `buf.WriteString(fmt.Sprintf(...))`
  → `fmt.Fprintf(&buf, ...)`. With a `%s` verb `fmt` prints a `[]byte` argument
  exactly as `string(payload)` did, so the emitted SSE bytes are identical —
  `gemini_usage_test.go` and `gemini_tool_calls_stream_test.go` exercise this
  path and pass unchanged.

Refs #1516
