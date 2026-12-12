### fix(db): read /v1/me model access on the request context

- Added `GetAllowedModelsContext` for the model-access read.
- `/v1/me` uses it with `r.Context()`, matching its usage-window read.
- Verified with a cancellation regression test plus the full db and chat suites.