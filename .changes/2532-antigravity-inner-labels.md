### fix(antigravity): carry the native identity labels inside the chat request

- The chat lane's inner request now carries the native trajectory labels beside `sessionId`, derived from the same identity as the wrapper's `RequestId`, so the two can never contradict each other (upstream 2ed59a16).
- Gemini 4 (Hydrogen) models no longer receive `temperature`/`topP`/`topK` on the chat lane — the same strip the image lane already applied (upstream stripGemini4SamplingParams).
- Regression fix for PR #2517's merge: the labels previously reached only the wrapper and the image lane.
