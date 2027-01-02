### fix(clientconfig): preserve foreign agent.explorer config on opencode Reset
- why: opencodeAdapter.Reset appended deletion of agent.explorer outside the owned.explorer guard, wiping custom non-9router explorer configs
- what: move agent.explorer deletion inside if owned.explorer and tighten TestOpenCodeResetKeepsForeignKey to parse JSON and verify agent.explorer survives
- how verified: go test -count=1 ./internal/clientconfig/... (pass), Windows and Linux go vet (pass), go test ./internal/changelogfrag/... (pass)
