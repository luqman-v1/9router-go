# 2980 — fix(providers): restate canonical flags on the opencode-acp lane rows

Found in a round-2 origin/main audit (c5a0a6ed1); issue #2923.

- `internal/providers/caps_tables.go`: the opencode-acp rows pinned only
  Tools+limits, and the provider-override step short-circuits on a lane row,
  so the global exact rows for the same ids never ran on this lane. Eight
  rows restate the flags their canonical rows declare — Reasoning +
  ThinkingFormat "openai" for big-pickle, hy4-flash-free, iceman-free,
  nemotron-3.5-lightning-free and nemotron-3.5-super-vl-free; the full
  multimodal block (Vision/AudioInput/VideoInput) for mimo-v2.6-flash-free
  and muse-ember-1.1-free; Vision + the deepseek format for
  deepseek-v4.1-flash-free — keeping the lane's own windows. Without them the
  client's reasoning_effort was stripped before dispatch and image turns were
  flattened to placeholders.
- `internal/providers/testdata/thinking_levels.json`: gains the 12
  opencode-acp pairs captured from upstream v0.5.109; six pairs where the
  lane's declarations beat the capture's generic fallback are documented in
  pendingUpstreamDivergences.
