### `9router connect` CLI command (Wave 5 #25)

- Add `9router connect <server-url>`: logs into the dashboard, reuses or creates a named API key, reads the model choices the operator already set on the server, and writes each selected client's own config file via the existing `internal/clientconfig` adapters. Ports the merged upstream contract (decolua/9router `31704db7`, `8a90d3c9`) without transliterating the JavaScript.
- `--dry-run` makes zero HTTP requests and zero disk writes; `--save` writes `<data-dir>/connect.env` (mode 600, bound to one server) only when asked; the dashboard password is never read from argv (`RejectPasswordFlag`) and never printed, and the API key is masked in every line of output.
- Verified with `go test ./internal/clientconfig/ ./cmd/9router-go/`, `go test -race ./internal/clientconfig/ -run TestConnect`, `gofmt -l`, and `go vet` on both packages; tests use isolated `t.TempDir()` homes and a loopback `httptest` fixture with synthetic credentials.
