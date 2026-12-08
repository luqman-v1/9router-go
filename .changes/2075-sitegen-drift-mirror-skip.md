### test(sitegen): skip the drift ratchets outside the gateway tree

`9router-go/wiki` mirrors `tools/sitegen/` and runs the same `go test
./tools/sitegen/...` gate its sync workflow applies, but the mirror has no
`internal/`. The three drift tests read `../../internal/providers/provider_registry.go`
and walk `../../internal`, so the wiki sync failed on every run since they
shipped — four cron runs and the first `gateway-release` dispatch included.

The tests now `t.Skip` when the gateway tree is not beside them. Detection uses
the same relative path the tests read, so a gateway checkout (CI included) still
runs every ratchet and a mirror without the source tree skips instead of
failing. Nothing about the provider ratchet, the route check or the provider
count check changes where the source tree exists.
