### fix(commandcode): re-apply CLI identity bump to command-code@1.100.1 and CommandCode-Session-Id on the alpha lane

- Re-applies the intended diff of #2992, whose merge only carried the changelog fragment (the "ci: re-run" commit on the branch reverted the code changes back to 1.96.1).
- The alpha lane (`provider_commandcode.go`), the generate lane (`provider_commandcode_go.go`) and the `providers_known.go` registry StaticHeaders now identify as `command-code@1.100.1` (the current npm-published CLI build, verified live).
- The alpha lane also sends `CommandCode-Session-Id: <threadId>` alongside `x-session-id` — the same header the goat lane already sends; requests without it are rejected.
