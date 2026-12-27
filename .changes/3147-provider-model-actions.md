### 🐛 Provider model actions render for every provider the backend can list

- The provider page gated "Check Latest Models" and "Import from /models" on two hand-copied frontend lists that drifted from the backend's listing chain: github, codebuddy-cn/intl, free-pi, nous, hcnsec, workbuddy, minimax and commandcode-goat had the backend branch but no menu entry, and roughly fifteen more listable providers never got "Import from /models".
- `GET /api/providers/catalog` now serves a server-computed `canListModels` set, derived from the same branch chain the listing endpoint dispatches on; the page gates both actions on it and the drifted lists are deleted.
- kimi-coding and deeprelay publish no live feed and had no dashboard catalog block, so their pages rendered an empty grid and hid "Check All Models" while /v1/models served their registry models; both now carry `models.ts` rows mirroring the Go registry exactly (parity-test enforced).
