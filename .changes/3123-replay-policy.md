### feat(thinking): per-provider replay scope and recovery policy seam

- Signed-thinking replay is now policy-driven per provider (#3093): `9ROUTER_REPLAY_SCOPE=<provider>=session` shares stored signed turns across connections (default `connection` keeps today's per-connection binding), and `9ROUTER_REPLAY_RECOVERY=<provider>=none` disables the rejected-thinking 400 retry ladder (default keeps it). A pairless bare value sets the default for every provider.
- Defaults are identical to the previous behavior — this lands as a pure configuration seam; endpoint overrides, dashboard settings fields, and issuer-rejection records are stated as residual gaps on the issue.
