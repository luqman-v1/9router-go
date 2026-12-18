### feat(routing): wildcard model routing for unregistered model ids

- A combo member spelled `provider/*` (or the bare `*`) is a routing wildcard: when no registered route resolves a requested id, it is forwarded literally to a provider whose connection advertises it — new upstream models work with zero re-registration (LiteLLM `model_name: "*"` parity).
- The id is never blind-forwarded: it is accepted only from the operator's pinned `enabledModels`, the connection's live catalog, or the static registry — the same precedence `/v1/models` publishes — so an id the upstream cannot serve still fails with the existing resolution error.
- Precedence is unchanged: exact registered members (combos, aliases, nodes, the bare-provider fallback) always win; the wildcard is consulted only at the final resolution miss. The per-key allowlist (including the `!*` deny-all) gates the wildcard-resolved id exactly as it gates registered ids, and smart-rule membership semantics are untouched.
