### Keep Gemini thought signatures out of tool call IDs

- Streaming and non-streaming tool calls no longer append a thought signature to the ID, so long signatures do not exceed client ID limits (Closes #3231).
- The gateway restores signatures from the scoped store on replay and still accepts older IDs containing `__ts__`.
