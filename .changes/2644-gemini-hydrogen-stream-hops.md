### feat(antigravity): run long-decode continuation hops on streaming requests

Upstream parity: decolua/9router@109e4816.

- A Hydrogen stream that still holds `max_output_tokens` budget ends hop 1 with `finishReason: CONTINUATION` and a `continuationToken`. The gateway now re-sends the identical request with that token inside the Cloud Code envelope, joins every hop's parts into one model turn, hides the intermediate finish so the client's turn stays open, and offsets each hop's `usageMetadata` by the totals of the hops before it.
- The hop loop previously ran only on the JSON path, so a streamed long-decode answer ended at hop 1: the `CONTINUATION` finish was folded to the client's `stop` and the client saw a silently truncated answer carrying only hop 1's parts and usage.
- A continuation hop that fails, aborts, or reaches the hop cap closes the turn as a truncated `MAX_TOKENS` carrying the summed usage, so a truncated answer never reads as a finished one.
- The next hop is rebuilt by the same translator and envelope builder that produced hop 1, so every lane transform is applied again; the token rides inside `request.continuationToken` (top level for a plain Gemini body) and never reaches the client.