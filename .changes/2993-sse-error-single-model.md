### Streaming requests dispatched to a single model now get SSE-framed terminal errors

A streaming `/v1/messages` or `/v1/chat/completions` request whose single model's upstream failed (e.g. a 429) used to receive the error as a bare JSON document, while the same request through a combo was framed as an SSE event (`data: {error}` + `data: [DONE]`). A strict SSE reader could not parse the bare document at all. The single-model and fusion dispatch paths now frame terminal errors through the same helper the combo path uses; non-streaming replies are unchanged.
