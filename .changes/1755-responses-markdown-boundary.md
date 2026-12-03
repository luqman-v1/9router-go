### Responses stream holds back split Markdown fence/bold boundaries

- `/v1/responses` streaming `text_delta` emission now defers a trailing incomplete Markdown opener (1-2 backticks, ```+info string, or 1-3 asterisks in an opener context) to the next chunk, so a fence or bold marker split across chunks is emitted in one piece; `closeMessage` flushes any held run as a final delta so the concatenated output equals the whole answer with no dangling run. Underscore emphasis is outside this scope.
- Every held suffix is bounded by `maxMarkdownHold`: an inline/asterisk run longer than the cap is emitted whole, and a fence-info run longer than the cap is emitted whole rather than held, so the buffer cannot grow unbounded.
- Mirrors upstream OmniRoute `markdownBoundary.ts` (`1b39873e`, secondary prior art). Non-stream and JSON-mode paths untouched; existing #747 tool/JSON deltas unaffected.
- Verified: table-driven red/green in `responses_markdown_test.go` (split markers, closing fence, trailing flush, cap bounds), focused `-race`, and full `internal/translator` package green.
