### feat(claude): live model list over the OAuth lane

Upstream decolua/9router@43bc940e parity (the commit's second half — the
auto-updating CLI version was already carried here): a Claude Code OAuth
connection now lists models through Anthropic's `/v1/models` with the OAuth
bearer and the `oauth-2025-04-20` beta header, as a `claude` case beside the
existing `anthropic` x-api-key case.

The x-api-key spelling answers 401 for an `sk-ant-oat` token, which is why
upstream split the two entries; the api-key lane is unchanged and a test pins
that it never carries the beta header. A newly released Claude model appears
on /v1/models without waiting for a release.
