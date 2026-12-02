### Responses terminal status maps content_filter/length to response.incomplete

- `/v1/responses` now reports a plain text turn cut by `finish_reason` `content_filter` or `length` as `response.incomplete` with `incomplete_details.reason` (`content_filter` / `max_output_tokens`), mirroring the OpenAI Responses contract and upstream OmniRoute `responsesTerminalStatus.ts` (`332e93b95`, secondary prior art).
- A shared `applyFinishReasonIncomplete` helper runs before items close so streaming and non-streaming (`ChatResponseToResponses`) agree; it never overwrites the existing #747 truncated-tool-argument reason.
- Verified: table-driven red/green in `responses_incomplete_test.go`, focused `-race`, and full `internal/translator` package green.
