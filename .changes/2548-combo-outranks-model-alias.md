### fix(models): a stored combo outranks a model alias of the same name

Ports the alias-resolver precedence from the OmniRoute contract (`src/lib/modelAliasResolver.ts`, reference repo `diegosouzapw/OmniRoute`).

- `internal/handlers/chat/resolution.go` — the stored-combo check now runs before the `modelAliases` check, matching `resolveModelAliasWithSeedFallback`, which consults `getComboByName` first because "combo routing takes precedence over individual model aliases". The alias path was hijacking a combo's own name, so a client that asked for the combo was handed one unrelated model.
- `internal/handlers/dashboard/name_guard.go` — the `MODEL_ALIAS_CONFLICT` rationale follows the new order; the refusal itself is unchanged.

Not ported, deliberately: `DEFAULT_MODEL_ALIAS_SEED` (its provider ids are OmniRoute's own catalog, which §1.5 forbids porting verbatim), and the array / `{provider, model}` target forms, for which 9router-go has no writer.