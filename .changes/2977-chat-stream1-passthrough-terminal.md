### fix(chat): passthrough streams now close with the frames their upstream never sent

- Track `hasTerminal`/`hasDone` per relayed payload in the `!translate`
  branch of `handleStreamResponse` and synthesize the missing close after
  the scan: the `network_error` truncated terminal + `data: [DONE]` on a
  clean EOF, or the classified in-band error frame on a read error —
  the same frames `sseCopier.finish`/`abort` already write on the
  executor lanes (frames exported as `SSETruncatedTerminal`/`SSEDoneFrame`).
- The Claude-native passthrough lane closes with the Anthropic shape
  instead: the `event: error` frame plus `event: message_stop`, matching
  the executor's Claude passthrough.
- Strict OpenAI clients no longer fail a truncated relay with
  "stream closed before a finish_reason was received", and truncated
  text is no longer presented as a complete answer (upstream 93001213).
