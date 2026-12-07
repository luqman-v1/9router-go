### fix(proxy): stop writing the Gemini 400 request body to a predictable /tmp path

`ForwardGemini` (`internal/proxy/gemini.go`) dumped the full upstream request
body to `/tmp/9router-gemini-400.json` on every 400 and to
`/tmp/9router-ag-debug.json` whenever the error body mentioned a thought
signature — fixed names, mode 0644, never cleaned. On a shared host that is a
predictable-path symlink target (`os.WriteFile` follows a pre-created symlink
and overwrites its target) and a world-readable copy of every prompt the
gateway sends.

- Both `os.WriteFile` calls are removed, and the now-unused `os` import with
  them. The post-mortem record stays in the log: the `log.Warn` call on the
  400 path already carries the upstream error and a truncated preview of the
  request body (8000 bytes), and the thought-signature path carries its own
  preview (4000 bytes).
- Chose removal over a flag-gated dump in the gateway's data directory: the
  repo has no other debug-dump precedent to follow, and a dump nobody enables
  by default is dead code that still ships a disk artifact of user prompts. If
  a capture is ever needed again, the repo's own writer —
  `atomicfile.WriteFile` with `constants.FilePermKey`, inside
  `config.ResolveDataDir()` — is the shape it must take; never a shared path.
- Regression tests: neither old path is created on a 400 (both the plain
  INVALID_ARGUMENT and the thought-signature branch), and a symlink
  pre-created at the old name is not followed — its target keeps its content.

Verification (targeted runs only, no `go test ./...`):

```
go test -count=1 -run 'TestForwardGemini400WritesNoTmpFile|TestForwardGemini400SymlinkTargetUntouched' ./internal/proxy/
go test -count=1 -timeout 900s ./internal/proxy/
gofmt -s -w internal/proxy/gemini.go internal/proxy/gemini_debug_dump_test.go
golangci-lint run --new-from-rev=$(git merge-base origin/main HEAD) ./...
```

Revert probe: with `internal/proxy/gemini.go` restored to base and the new
tests kept, both tests fail — the old paths exist after a 400 and the symlink
target is overwritten with the request body. With the fix, both pass.

Refs #2034