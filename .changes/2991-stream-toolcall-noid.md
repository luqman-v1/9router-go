### fix(translator): open a content_block for id-less streaming tool-call deltas

- OpenAI→Claude streaming now registers the tool_use block when the first delta for an unseen tool index carries a function name but no id, minting `call_<tool>_<idx>_<nano>` (same shape as Gemini-origin ids). Older llama.cpp/new-api style upstreams stream `{index, function:{name}}` with no id, and the `tc.ID != ""` guard skipped block registration while the arguments kept buffering — at finish the flush loop ranges over registered calls only, so the client saw text but no tool call at all (#2932).
- Arguments-only deltas for an index with neither registration nor name stay dropped, unchanged.
