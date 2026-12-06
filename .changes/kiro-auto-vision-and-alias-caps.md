### Fixed

- Declare `Vision: true` for Kiro's `"auto"` router mode in `providerCapabilities["kiro"]` and resolve provider aliases via `providers.ResolveAlias` inside `modelSatisfiesHard` so `kiro/auto` and alias-prefixed pool/combo entries remain eligible for vision turns (Closes #1968).
