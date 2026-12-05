### refactor(executor): split the OpenCode Zen dispatch from its three per-protocol forwarders

`internal/proxy/executor/opencode_zen.go` was 666 LOC. The dispatch that picks
a lane and the three lanes themselves share only the URL/header helpers:

| File | LOC | Domain |
|---|---:|---|
| `opencode_zen.go` | 399 | Choosing the lane: the mode consts, `zenBaseURL`, `isRelayConfig`, `ServesMessagesEndpoint`, `zenTargetFormat`, `clientFormatFor`, `zenRequestMode`, `ForwardOpencodeZen`, `zenChatLaneBody`, `zenShapedBody`, `reqCtx`, `stripOpenCodePrefix`, `zenHeaders`, `zenAuthHeaders`, and the body shaping helpers (`normalizeZenResponsesBody`, `applyZenResponsesReasoning`, `withJSONFields`, `copyHeaders`, `mergeToolNameMaps`, `firstNonNil`, `upstreamStatusError`) |
| `opencode_zen_forward.go` | 284 | The three lanes: `forwardZenChat`, `forwardZenResponses`, `forwardZenMessages` |

No behavior, header, lane-selection rule, or body-shaping change. Declaration
set 23→23; the non-blank line multiset differs only by the four checked-close
fixes below plus the one extra `package`/`import` header.

**Provider note.** This file serves the `opencode-zen` lane only. The split
moves its functions within the same package and touches no dispatch: nothing
here can make an `ag/` model reach a Zen endpoint or the reverse, because the
chain from `provider` to these functions runs through the registry, not
through a name check. `AGENTS.md` §3.A holds by construction.

### Lint on the moved code

Four `errcheck` findings the baseline hid, all in the forwarders:

| Site | Fix |
|---|---|
| 3× `defer resp.Body.Close()` | `defer func() { _ = resp.Body.Close() }()` |
| `defer stallReader.Close()` | `defer func() { _ = stallReader.Close() }()` |

Refs #1516
