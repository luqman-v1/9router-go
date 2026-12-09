### Fixed

- A replaying client (Hermes and friends) echoes a reasoning field on the
  assistant turn of its history, and that echo reached AMD's Radeon Cloud
  chat-completions endpoint untouched — which answers 400 and names the
  rejected parameter, so a multi-turn conversation to an AMD node hard-failed
  while the same conversation's first turn worked. AMD now joins groq,
  mistral and cerebras in the strict-reasoning-removal set, and the echo is
  stripped from assistant history on the way upstream. The node is matched by
  its `openai-compatible-chat-amd` id family rather than one exact id, because
  custom-node suffixes are operator-chosen.

Closes #2116
