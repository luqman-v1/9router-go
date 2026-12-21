### fix(commandcode): bump CLI identity to command-code@1.100.1 and send CommandCode-Session-Id on the alpha lane

- npm `command-code` now publishes **1.100.1**; the compiled identity headers (`x-command-code-version`) still send 1.96.1 (alpha lane), 1.96.2 (`commandcode-go` /v1/generate lane), and the matching `providers_known.go` StaticHeaders. Providers that gate on the CLI version answer 403 "This version ... is no longer supported" to stale identities.
- Bumped all three sites to 1.100.1 (executor alpha lane, `commandCodeGoCLIVersion`, both `providers_known.go` entries).
- The alpha lane (`provider_commandcode.go`) now also sends `CommandCode-Session-Id: <threadId>` alongside `x-session-id` — the same header the goat lane already sends (`commandcode_goat.go`); requests without it are rejected.
- Tests pinning 1.96.1/1.96.2 updated to 1.100.1 (executor, chat handler, integration).
