### feat(xiaomi-mimo): publish the v2.6 dual-route family

Upstream parity: decolua/9router@5f925cf9.

- The xiaomi-mimo registry serves mimo-v2.6-pro / mimo-v2.6-flash / mimo-v2.6-pro-ultraspeed (upstreamModelId `xiaomi/mimo-v2.6-*`); this gateway's catalog stopped at the v2.5 family, so the dual-route models could not be selected or routed.
- All three ids resolve 1048576/131072 through the shared `*mimo*v2.6*` pattern row; the test asserts the resolved value per §3.E.
- Verified red on base (three "catalog does not publish" lines) and green on branch; the providers suite including the web catalog parity gate passes.
