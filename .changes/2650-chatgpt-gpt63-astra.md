### feat(chatgpt): publish gpt-6.3-astra on the plan lane

Upstream parity: decolua/9router@467e8ed7 (v0.6.2).

- The ChatGPT plan provider's static list gained `gpt-6.3-astra` ahead of `gpt-6.2-sol`; the plan entry stopped at 6.2, so the id never reached `/v1/models` or the picker even though the executor would serve it.
- The plan caps table gains the id's row (`codexGpt56Caps(272000)`, the family window every sibling plan id uses), so the id resolves its declared window instead of the generic `*gpt-6*` pattern's 1050000. No `[1m]` variant — the plan lane carries base ids only.
- Verified red on base (the plan catalog assertion) and green on branch; `bun test src/lib/models` 36 pass.
