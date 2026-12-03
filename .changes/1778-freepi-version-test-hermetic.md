### test: make two timing-dependent tests deterministic again

**free-pi dialled the live version feed.** `ResolveFreePiClientVersion`
refreshes `GET /client-version` before it answers, and two of the three free-pi
test files in `internal/proxy/executor` never installed
`providers.SetFreePiClientVersionEndpointForTesting`. The package therefore
dialled api.freepi.ai, and
`TestFreePiForward_SendsSessionHeadersAndLeavesBodyAlone` compared the header
built from that live answer against the compiled
`providers.FreePiClientVersion`. The feed moved from `0.6.28` to `latest:
0.6.29`, so an unchanged tree started reporting `x-client-version = "0.6.29",
want "0.6.28"` and failed `test`, `Coverage` and `Race detector` for every
branch cut from `main`.

A `TestMain` in the package now points the refresh at a closed local port: the
refresh fails, the resolver falls back to the compiled constant, and the
assertion tracks that constant instead of pinning a second copy of the version
number. `free_pi_version_test.go` still stubs the endpoint where it needs a
real snapshot and restores the `TestMain` one.

**The Gemini keep-alive test waited out its own deadline.**
`HeartbeatWriter` skips a tick whose stream was written within the interval, so
the shipped 15s period emits the first keep-alive on the *second* tick — about
30s — and `TestGeminiStreamGenerateContent_KeepAliveIsEmptyFrame` waited for it
with a 30s deadline. Whether the frame beat the deadline came down to runner
speed: green on the un-raced `test` job, red twice under `-race`.

That is not a race and not a bug in the gateway; it is a test measuring the
clock. The keep-alive period is now a package-level value the test drives to
50ms (the shipped 15s default is unchanged), and the deadline drops to 5s — a
hundred ticks of headroom instead of a coin flip. The test went from 30.2s to
0.12s.

Verified: `go test ./internal/proxy/executor/ -count=1` green (31.3s),
`go test ./internal/handlers/chat/ -count=1` green (180.1s), `go vet` clean on
both packages, and the previously failing free-pi assertion still fails on a
clean `luqman/main` worktree — so the new files are what fix it.
