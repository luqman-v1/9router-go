### refactor(headroom): split the client transport from tool-output projection and validation

`internal/headroom/client.go` was 778 LOC. The package already keeps its parts
apart (`builtin.go`, `detect.go`, `guard.go`, `gateway_tools.go`), so this
continues that layout:

| File | LOC | Domain |
|---|---:|---|
| `client.go` | 317 | Transport: `DefaultTimeoutMs`, the engine consts, `NormalizeEngine`, `HeadroomClient`, `NewClient`, `NewClientWithEngine`, `NewHeadroomClient`, `Compress`, `callCompress` |
| `client_tooloutput.go` | 232 | Native tool-output projection: `toolOutputMaxDepth`, `toolOutputTarget`, `toolOutputProjection`, `compressNativeToolOutputs`, `collectNativeToolOutputText`, `visitToolOutputText`, `visitToolOutputValue`, `applyToolOutputText` |
| `client_validate.go` | 205 | The guard on a compressed answer: `validateMessagesPreserved`, `validateContentBlocks`, `toFloat64` |
| `client_builtin.go` | 82 | `compressNativeBuiltin`, `compressBuiltin` |

No behavior, timeout, depth limit, or validation rule changed. Declaration set
21→21; the non-blank line multiset is identical apart from the three extra
`package`/`import` headers.

**Validation stays its own file on purpose.** `validateMessagesPreserved` and
`validateContentBlocks` are the guard that refuses a compressed body which
dropped a message or a content block — the only thing standing between a
lossy upstream answer and a client that silently loses data. Keeping them
separate from both the transport that calls them and the projection that
produces the candidate means a change to *what is accepted* is always a review
of that file alone.

Refs #1516
