### fix(chat): claude-upstream stream aborts now end in-band

- A mid-stream read failure on the OpenAI-client-on-Claude-upstream lane
  (`handleClaudeUpstreamStream` — stall watchdog, RST, deadline) now writes
  `BuildStreamErrorBytes(ClassifyStreamAbort(err), SSEFormatOpenAI)` plus its
  closing `data: [DONE]` through the heartbeat writer before the error is
  returned, mirroring `sseCopier.abort` (upstream 93001213).
- The 200 is already on the wire when the abort fires, so the failure is only
  reportable in-band; without the frame an OpenAI client kept a bare truncated
  chunk stream and read cut-off text as a complete answer.
