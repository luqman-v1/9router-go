Ports four small upstream fixes from decolua/9router v0.6.13 (upstream 5941f910, 275f564d, 4ce08eec, 5c66c584 + 804f7fb2), verified against the merged upstream commits, not open PRs:

- kimi: recognize `k3.2-flash` on the Kimi Code lane (caps contextWindow 1048576, vision/video/reasoning, thinking format kimi) and list it in the registry + dashboard catalog.
- capabilities: `qwen4-35b-a3b` on alitp-intl, qwencloud and alims-intl resolves with vision+video input (1M window / 262144 max output) on every lane.
- vercel-ai-gateway: the chat lane lifts OpenRouter-style reasoning aliases (`delta.reasoning`, `reasoning_details[]`); the lift is additive and a no-op when the upstream already emits `reasoning_content`.
- nvidia: self-prefixed ids (`nvidia/<model>`) resolve caps, and the wire model restores the `nvidia/` prefix on chat and embeddings lanes (registry ids first; vendor-prefixed ids untouched).
- video: a creation POST is sent once — an ambiguous transport failure is never replayed direct; only a failure that proves the request never left (proxy CONNECT refusal / refused proxy dial / TLS tunnel failure) may fall back.

Provider isolation per AGENTS.md §3: the nvidia restore is registry-scoped (bare ids only, vendor-prefixed ids untouched), never substring routing to a sibling provider.
