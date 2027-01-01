### Fixed

- Apply armed jailbreak presets to native `/v1/responses` requests and inject them into the Responses `instructions`/`input` wire shape using the configured position and chat mode.
- Resolve Responses-lane presets with the original client model id while recording one usage hit per forwarded request.
