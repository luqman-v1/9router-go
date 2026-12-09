### Fixed

- A custom model registered under an id the static catalog already owns — the
  natural way for an operator to declare caps for their own endpoint — silently
  lost every declared capability. Two separate drops: the caps endpoint skipped
  colliding custom rows outright, and the capability resolver's layers only fill
  what is still unset, so a catalog row that positively says
  `reasoning: false` swallowed the operator's `reasoning: true` anyway. Declared
  caps are now merged additively — a catalog true stays true, the declaration
  flips a false it positively claims — while the existing precedence for
  limits (the catalog's context window and output ceiling win) is unchanged.

Refs #2116 family (upstream parity: "honor the caps a user declares for a custom model")
