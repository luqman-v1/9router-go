### fix(qoder): PAT auth and quota, model routing, and queue wait

Closes #2801.

- Resolve PAT credentials before checking for a missing user ID so the job-token exchange can recover the account identity. Non-PAT credentials still require a stored user ID.
- Exchange PATs for job tokens before reading dashboard quota, rather than showing an expired-auth error for a valid PAT.
- Preserve the catalog's `model_config.source` so Qoder honors the selected model instead of silently routing to Qwen3-Max.
- Follow the published `@qoder-ai/qodercli` version, with a bundled fallback and a `QODER_CLI_VERSION` pin.
- Lower the default model-queue wait budget from 600s to 120s. When another queue wait will not fit, return a retryable 503. `QODER_MODEL_QUEUE_MAX_WAIT_MS` still overrides the default.
