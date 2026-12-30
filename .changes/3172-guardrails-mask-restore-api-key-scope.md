### feat(guardrails): fall back to API key identity for reversible mask restore

- Reversible guardrail mask restore now scopes entries by `(keyID, sessionID, placeholder)` instead of `sessionID` alone (#3172). Authenticated clients that do not send a session header fall back to their API key ID and get restoration across buffered, streamed, and streamed tool-call argument responses, while different keys remain isolated even when sharing a client-chosen session header and keyless sessionless requests still record nothing.
