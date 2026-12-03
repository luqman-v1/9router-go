### test(freepi): keep the free-pi tests off the live version feed

`ResolveFreePiClientVersion` refreshes `GET /client-version` before it answers,
and two of the three free-pi test files in `internal/proxy/executor` never
installed `providers.SetFreePiClientVersionEndpointForTesting`. The package
therefore dialled api.freepi.ai, and
`TestFreePiForward_SendsSessionHeadersAndLeavesBodyAlone` compared the header
built from that live answer against the compiled
`providers.FreePiClientVersion`.

That turned `main` red without a code change: the feed moved from `0.6.28` to
`latest: 0.6.29`, so the test reported `x-client-version = "0.6.29", want
"0.6.28"` and failed `test`, `Coverage` and `Race detector` for every branch
cut from `main`.

A `TestMain` in the package now points the refresh at a closed local port, so
the refresh fails and the resolver falls back to the compiled constant — the
assertion tracks that constant rather than pinning a second copy of the version
number. `free_pi_version_test.go` still stubs the endpoint where it needs a
real snapshot, and its cleanup restores the `TestMain` one.

Verified: the previously failing test passes, `go test ./internal/proxy/executor/`
is green (31.3s), `go vet` is clean, and the same test still fails on clean
`luqman/main`, so the new file is what fixes it.
