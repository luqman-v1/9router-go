### feat(minimax-cn): publish MiniMax-M3.1-Flash on the China lane

Upstream parity: decolua/9router@c3c10f05 (v0.6.2).

- The China registry catalog lists MiniMax-M3.1-Flash; the `minimax-cn` lane in this gateway did not, so the dashboard picker and `/v1/models` hid a model the gateway routes.
- Published catalog entry + dashboard `web/src/lib/models.ts` entry now mirror the `minimax` block; capability resolution is unchanged (1M window, openai thinkingFormat, asserted for both lanes in `TestMiniMaxCNCarriesM31Flash`).
- Verified red on base (catalog assertion + web catalog parity gate) and green on branch.
