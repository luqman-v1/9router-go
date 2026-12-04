### refactor(chat): split the chat handler constructor and combo expansion from model resolution

`internal/handlers/chat/resolution.go` was 663 LOC mixing three things a reader
approaches separately: how a handler is built, how a combo expands into member
models, and how one request's model is resolved down to a provider+wire model.

| File | LOC | Domain |
|---|---:|---|
| `resolution.go` | 460 | Resolution: `ResolveModel`, `resolveModelWithPrefs`, `resolveProviderAlias`, `resolveModelEntry`, `resolveModelEntryGuarded`, `resolveModel`, `resolvePrefixProvider`, `wireModelForNode`, `resolveComboRouting`, `isCopilotResponsesModel` |
| `resolution_combo.go` | 150 | Combo expansion: `normalizeWebComboSeats`, `expandComboModels`, `flattenComboModels`, `stripModelContextMarker`, `codexOnlyModelSlug` |
| `resolution_handler.go` | 102 | `NewChatHandler`, `SetRateLimiter` |

No behavior, resolution order, prefix rule, or combo-expansion rule changed.
Declaration set 17→17; the non-blank line multiset is identical apart from the
two extra `package`/`import` headers.

**The constructor moves out because it is the only thing here that wires
dependencies.** `NewChatHandler` takes the repo and the token-saver config and
returns a ready handler; every other function in the file needs a populated
handler to do anything. Reading `resolution.go` to understand resolution no
longer means passing over 78 lines of field assignment first.

Refs #1516
