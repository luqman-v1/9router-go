### Fixed

- Return the original request body instead of `nil` when `InjectSystemPrompt` skips a duplicate prompt in OpenAI Chat `messages[]` or Responses `input[]`, preventing callers like `ApplyReaAllow` from wiping the request body.
