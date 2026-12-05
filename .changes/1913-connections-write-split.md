### refactor(dashboard): split the connection create handler from the update handler

`internal/handlers/dashboard/connections_write.go` was 602 LOC holding two
handlers, a shared request type and one decoder. `HandleCreateConnection`
(239 lines) and `HandleUpdateConnection` (279 lines) are near-independent: they
share only the request struct and `decodeConnectionData`.

| File | LOC | Domain |
|---|---:|---|
| `connections_write.go` | 324 | `createConnectionRequest`, `isCompatibleNodeProviderID`, `HandleCreateConnection`, `decodeConnectionData` |
| `connections_update.go` | 295 | `HandleUpdateConnection` |

No behavior, validation rule, status code, or field mapping changed.
Declaration set 5→5; the non-blank line multiset is identical apart from the one
extra `package`/`import` header.

The decoder stays with create because create is its only caller. The point of
the split is that the two handlers were already 239 and 279 lines in one file —
a reader changing one had to scroll past the other, and a diff touching both
was unreadable.

Refs #1516
