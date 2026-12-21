### 🔒 suggested-models fetch refuses private targets (#2941)

- `GET /api/providers/suggested-models?url=` no longer fetches arbitrary caller-supplied URLs: http/https only, loopback/RFC1918/ULA/link-local-metadata IP literals refused, and every resolved dial address is judged by the strict SSRF dialer regardless of `ALLOW_PRIVATE_NETWORKING`.
- Redirects are re-validated per hop, so a feed that 302s to `127.0.0.1` or the cloud-metadata endpoint is refused before it is dialled; the handler answers with its usual empty catalogue instead of probing internal services.
