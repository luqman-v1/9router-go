### fix(nvidia): wait through NIM media screening instead of 502ing at the 2-minute header bound

- Vision (image-bearing) requests to any NIM model died with a router-issued 502 at exactly 120s — the shared `DefaultResponseHeaderTimeout` — whenever NVIDIA's media screening held the response headers longer than that (streaming and buffered alike). The nvidia lane now carries its own response-header wait: default 5 minutes (undici's `headersTimeout` default, the effective bound of the upstream Node gateway, whose `proxyFetch.js` configures none), overridable with `NVIDIA_RESPONSE_HEADERS_TIMEOUT_MS`, clamped to the shared 30-minute ceiling.
- The lane's derivation mirrors the MiniMax Code pattern (`proxy.WithResponseHeaderTimeout` + memoized client), never mutates the base client, and covers both the first attempt and the `OnUpstreamError` replay.
- Other providers keep the shared 2-minute bound unchanged.
