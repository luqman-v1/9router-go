### Codex / image models

- Codex image models (`cx/gpt-image-*`) are now discoverable: `GET /v1/models/image` lists them (resolvable as `codex/{model}`), the Text to Image dashboard shows them instead of "No models registered for this kind.", and `GET /v1/models/info` advertises `/v1/images/generations` for them instead of `/v1/chat/completions`. The image listing no longer requires a provider `ImageURL`, so Responses-API image lanes (Codex) are admitted from their catalog alone; `gpt-image-2.6-flare`/`sunburst` also gained `kind: image` and `ImageOutput` caps in the backend registries.
