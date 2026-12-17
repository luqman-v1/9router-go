### Streaming
- Preserve SSE event boundaries when the OpenCode execute bridge replays held tool-call and finish chunks, so clients receive separate JSON events.
- Pass through named, multiline, and oversized SSE events rather than trying to rewrite them. This does not repair generic packed SSE.
- Propagate client write errors from bridge replay and SSE end-of-stream handling.
