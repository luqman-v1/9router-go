### test(sitegen): skip the drift ratchets outside the gateway tree

`9router-go/wiki` mirrors `tools/sitegen/` and runs the same `go test
./tools/sitegen/...` gate its sync workflow applies, but the mirror has no
`internal/`. The three drift tests read `../../internal/providers/provider_registry.go`
and walk `../../internal`, so every wiki sync run has failed since they shipped:
8 of the last 40 runs on `9router-go/wiki` — 5 `schedule` and 3
`repository_dispatch`.

The tests now `t.Skip` when the gateway tree is not beside them. Detection stats
`../../internal` as a directory rather than one file inside it, so a refactor
that splits or renames `provider_registry.go` cannot quietly turn the ratchets
into skips. A gateway checkout (CI included) still runs every ratchet; a mirror
without the source tree skips instead of failing. Nothing about the provider
ratchet, the route check or the provider count check changes where the source
tree exists.
