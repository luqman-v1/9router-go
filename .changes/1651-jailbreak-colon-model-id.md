### fix(jailbreak): resolve global persona bindings on model ids containing ':'
- A persona (jailbreak) binding that is global — armed for every key — on a model id
  that itself contains ':' (the free-tier suffix, e.g. `provider/model:free`) was never
  injected, while the dashboard still showed the toggle on. `buildJailbreakRuleset`
  classified bindings by the first colon in the stored key, so the global row
  `model:provider/model:free` was misfiled as a key-scoped binding
  (`model:<apiKeyID>:<modelID>`) and no request ever matched it.
- Classification now keys off the value's `APIKeyID`, which is set only by the
  key-scoped writer (`SetJailbreakKeyModelPreset`) and empty for globals, so it is the
  authoritative signal; the bare model id is the key minus that prefix. The other two
  readers (`HandleListJailbreakKeyBindings` and the second resolver path) already used
  the corrected `keyExact` map and are untouched.
- Verified with `TestResolveJailbreakDocColonModelIDIsNotKeyScoped`, which fails on the
  base (three assertions, the global-colon case) and passes with the fix, and pins the
  key-scoped precedence invariant. `go test ./internal/db/` and the chat jailbreak
  consumer suite are green.
