### providers

- Generic error rules now cover quota wording the table missed (upstream decolua/9router#89cc5698): `tokens per minute` / `requests per minute` earn a backoff and rotation instead of failing through with no verdict, and `exceeded your current quota` earns the quota cooldown instead of the transient default.
- `rate_limit_exceeded` is deliberately left provider-scoped: it is free-pi's own spelling and the vendor-code scope invariant keeps it in `ProviderErrorRules`.
