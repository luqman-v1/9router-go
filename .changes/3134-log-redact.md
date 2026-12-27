### fix(log): redact credential-shaped values before printing a log line

- `internal/log.output` renders through `redactSecrets`, masking the value of credential-shaped key/value pairs in both the JSON and text paths. Clears CodeQL `go/clear-text-logging` alerts #155/#156.
