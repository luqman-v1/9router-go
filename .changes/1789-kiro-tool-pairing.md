### fix(translator): Kiro rejects the whole request when a tool_use has no result in the next turn

**The current message was peeled from anywhere in history.** `kiroConvertMessages` scanned
`history` backwards for the last `userInputMessage` and lifted it out as
`currentMessage`. A transcript that ends on an assistant turn — the normal shape after a
tool call whose result the client has already consumed and then asked a follow-up on, and
every `/v1/messages` request Claude Code sends — therefore lost the mid-conversation
tool-result turn: it moved into `currentMessage` while the assistant turn that carried the
`toolUses` stayed in `history` as the final entry. Kiro answered
`400 TOOL_USE_RESULT_MISMATCH: messages.2: 'tool_use' ids were found without
'tool_result' blocks immediately after`.

Only a *trailing* user turn is peeled now. A conversation that ends on an assistant turn
gets a fresh placeholder user turn instead.

**The upstream contract is enforced locally.** `repairKiroToolPairing` now runs over the
finished turn list and does what Kiro requires before the request leaves the process: a
`toolUse` with no result in the immediately following turn gets a synthetic
`status: "error"` result, an assistant turn followed directly by another assistant turn
gets the user turn it is missing, and a `toolResult` answering nothing is dropped.
Previously a transcript with an unanswered call (a tool that never returned, or a
client-side cancel) spent an upstream 400 and failed the request; now it is answered as a
failed tool and the turn runs.

The `/v1/responses` CreateResponse fallback builds its `function_call` /
`function_call_output` items from this same `conversationState`, so both lanes get the
repair from one place.

Verified: `go test ./internal/translator/ ./internal/proxy/executor/ -count=1` green,
`go vet ./...` clean, `go test -tags=integration -count=1 ./internal/integration/...`
green, and a 300-transcript generated matrix (contiguous results, missing results, orphan
results, back-to-back assistant turns) satisfies the pairing invariant for every
`toolUses` → next-turn `toolResults` edge.
