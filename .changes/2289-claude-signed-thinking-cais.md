### Claude signed thinking

- `IsValidClaudeSignature` accepts the 'C' CAIS/CAQS envelope (protobuf magic + CAQS inner) the newest Anthropic models emit, so signed thinking from those models is no longer silently dropped.
- A new in-memory store keeps the signed thinking blocks Anthropic issued in the last hour per provider + model + connection, and splices them back in front of the tool_use they preceded on the next turn for clients that replay only reasoning text; on an Anthropic thinking-signature 400 the gateway resends once with the restored blocks dropped.
- The restore only applies to requests whose body enables thinking; a body without a thinking object passes through unchanged and no longer panics the forward path.