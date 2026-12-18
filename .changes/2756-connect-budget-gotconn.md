### Fixed
- **Transport** — Stop the 45s connect budget timer at `httptrace.GotConn` instead of waiting for `RoundTrip` to receive response headers, so slow non-stream or large-prompt upstreams honour `Transport.ResponseHeaderTimeout` without premature 502 aborts.
