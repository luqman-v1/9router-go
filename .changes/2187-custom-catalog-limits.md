### handlers

- A custom catalog gateway now publishes its declared token limits in /v1/models and /v1/models/info (upstream decolua/9router#a0cf3dd6). The catalog is keyed by the gateway's public prefix, while the capability chain is addressed with the provider node's storage id, which has no catalog entry of its own — so the substring table's floor was published instead. The new fill runs before the floor can claim the gap, on both endpoints, and only ever fills a zero.
