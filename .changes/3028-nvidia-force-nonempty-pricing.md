### fix(nvidia,pricing): inject force_nonempty_content for Nemotron 3.5 Lightning and update DeepSeek V4 Pro pricing

Ports upstream `decolua/9router@1e690018`:

- The nvidia executor now sets `chat_template_kwargs.force_nonempty_content` for
  `nvidia/nemotron-3.5-lightning-30b-a3b` (upstream
  `transport.quirks.forceNonEmptyContentModels`), preserving any kwargs the
  caller already sent and leaving every other model byte-identical.
- The canonical `deepseek-v4-pro` pricing row moves to the off-peak rates:
  $0.66 in / $1.98 out / $0.022 cached per 1M tokens.
