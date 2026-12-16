### feat(commandcode): publish google/gemini-4-carbon and claude-fable-5-2 on the cmc lane

Upstream parity: decolua/9router@60a1b365 (v0.5.119).

- The Command Code registry lists `google/gemini-4-carbon` and `claude-fable-5-2` so they reach the picker, `/v1/models`, combos and the selectable lists; they existed only in the goat-lane catalog, which the plain cmc lane does not serve.
- Both ids resolve their existing 1M / claude-adaptive rows through the shared tables; the test asserts the resolved window per lane.
- Verified red on base (both ids absent from the cmc catalog) and green on branch.
