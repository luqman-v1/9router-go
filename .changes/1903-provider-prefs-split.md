### refactor(chat): split the provider-preferences policy from its wire parsing and name matching

`internal/handlers/chat/provider_prefs.go` was 743 LOC. The policy, the wire
format and the provider-name matching change for different reasons:

| File | LOC | Domain |
|---|---:|---|
| `provider_prefs.go` | 389 | Policy: `providerPreferences`, `requirementSet` + `MarshalJSON`, `maxPriceCeiling` + `armed`/`permits`/`summary`, `providerPreferencesKey`, `nodePrefixToIDMap`, `enforcePrefs`, `canonical`, `active`, `filterCandidates`, `maxPriceCeiling.filterCandidates`, `filterByRequirements`, `requiredCapabilityKeys`, `allowsSingle`, `summary` |
| `provider_prefs_wire.go` | 205 | The request field: `providerPreferencesWire`, `takeProviderPreferences`, `parseProviderPreferences`, `stripProviderPreferencesField`, `spliceWithoutProvider`, `providerMemberValue` |
| `provider_prefs_names.go` | 146 | Matching a preference against a catalogue: `normalizeProviderToken`, `providerIDSet`, `providerIDList`, `entryProviderID`, `entryMatchesAny`, `spellingMatches`, `orderCandidates`, `splitProviderModel` |
| `provider_prefs_context.go` | 61 | `providerPreferencesFromContext`, `providerPrefsKey`, `withProviderPreferences`, `providerPreferences.reorder` |

No behavior, price ceiling, requirement rule or name-matching rule changed.
Declaration set 36→36; the non-blank line multiset is identical apart from the
three extra `package`/`import` headers.

**Wire parsing is separate because it is the part that touches a raw body.**
`takeProviderPreferences` and `spliceWithoutProvider` rebuild a client's JSON
byte-for-byte around a field they remove; they are the only place here that
manipulates the request bytes rather than a decoded value. Keeping them apart
from the policy means a change to the body surgery never hides inside a
policy diff — and the policy is what decides which connections a request may
reach.

Refs #1516
