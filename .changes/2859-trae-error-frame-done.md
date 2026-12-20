### Fixed
- Trae streaming relays now terminate with `data: [DONE]` after an upstream `event: error` frame, matching the transport-error and success exits. Previously the stream stopped right after the error chunk, which openai-style clients report as an unexpected end of stream.
- Verified with a focused streaming test that feeds an `event: error` frame from a fake Trae events endpoint and asserts `[DONE]` is the last frame.
