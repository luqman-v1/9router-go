### feat(providers): add Gemini Helium to gemini, antigravity, and agy-acp

- `gemini` exposes the native bare id `gemini-helium`; the native API rejects effort-suffixed tier ids.
- `antigravity`, `agy-acp`, and `ag` expose `gemini-helium` plus `gemini-helium-xhigh`, `gemini-helium-high`, `gemini-helium-medium`, and `gemini-helium-low`; bare `gemini-helium` maps to the `high` backend tier.
- Added capabilities, thinking levels, token limits, pricing, Antigravity quota tracker rows, `agy` session roster entries, and dashboard provider catalogs for the new family.
- Verified with provider/translator/pricing/ACP/dashboard/chat Go tests and the frontend model/quota suites.
