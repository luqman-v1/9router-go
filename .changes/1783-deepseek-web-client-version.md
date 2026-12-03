### fix(deepseek-web): send the site's current client version (2.10.0)

- Why: DeepSeek raised the minimum web client version and now answers a stale one with `code 40005: CLIENT_VERSION_TOO_LOW`, so every deepseek-web turn failed on release 1.9.18-exp.6 (#1748).
- What: `deepSeekWebClientVersion` moves from the 2.5.0 stamp shipped since #538 to 2.10.0, the version the live chat.deepseek.com bundle sends as of the 2026-12-02 capture; both header spellings (`X-Client-Version`, `x-client-version`) read the same const.
- How verified: `go test -count=1 ./internal/proxy/executor/ -run DeepSeek` green (the browser-parity tests pin the const and the site's header block); `go vet` clean; all six `CROSS_TARGETS` pairs build with `CGO_ENABLED=0`. Live end-to-end not provable on this host — the stored deepseek-web userToken is expired (401), so the wire proof is the pinned header block, not a real turn.
