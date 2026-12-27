### Fixed

- A Codex account whose plan lacks the requested model (400 "not supported when using Codex with a ChatGPT account") no longer takes the model down for the other accounts: the model is locked on that account for 5 minutes, the next account serves the turn, and the refusal does not count toward the shared per-model breaker.
- A model suffix such as `(fast)` no longer hides a Codex account whose `enabledModels` lists the base model.
