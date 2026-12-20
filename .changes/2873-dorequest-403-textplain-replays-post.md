### fix(proxy): stop replaying an endpoint's own 403 as a proxy failure

- A 403 that arrives as a full HTTP response is now treated as a proxy refusal only when it carries `X-Proxy-Error`, the marker the proxy stack itself sets; a `text/plain` 403 from the endpoint surfaces as an `UpstreamError` instead of triggering a direct replay of the non-idempotent paid POST (#2814).
- Transport-error refusals (CONNECT failures, allowlist blocks) keep their classification and replay behaviour; an assigned pool's 403-response refusal still never egresses direct.
