### feat(cursor): publish the Grok account catalog ids

Upstream parity: decolua/9router@0518d09c (v0.6.2).

- The cursor account catalog lists grok-4.7/4.6/4.5/4/3 and grok-composer-2.5/2; this gateway stopped at gpt-5.3-codex, so a Cursor connection could neither list nor route any Grok model. GetUsableModels cannot refresh the list from a pod without direct Cursor egress, so the static seeds are the only source.
- Only the catalog ids port: AgentService proxying and DPoP session refresh have no counterpart in this gateway's MITM capture path.
- Verified red on base (one "catalog does not publish" line per id) and green on branch; the providers suite including the web catalog parity gate passes. No window is asserted for grok-3 / grok-composer-* — upstream publishes none.
