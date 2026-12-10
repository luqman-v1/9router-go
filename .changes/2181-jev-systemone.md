### providers

- opencode-go now serves the Jev System One lane (upstream decolua/9router#78b84935): `jev-1.14` is registered with kind `systemone` (so it lands on the System One list and off the LLM list in /v1/models), and the provider carries `SystemoneURL` — the chat base URL swap would hit `/inference/go/openai/v1/systemone`, a path upstream does not serve.
