### fix(quota): handle unreported Ollama Cloud limits

Upstream parity: decolua/9router `4a9d3ae2`.

- `internal/handlers/dashboard/usage_ollama.go`: a connection that is live but
  answers `/api/usage` and `/api/balance` with no quota windows now reads
  "Ollama Cloud did not report quota data for this connection." The old wording
  said "No usage limits reported", which claimed the account had no limits
  instead of saying no data came back.
- `web/src/components/quota/parse.ts`: the Ollama empty row's fallback message
  carries the same wording, so a payload with no message still reads as no data.
- The aggregate is otherwise untouched: a connection that did report keeps its
  quota rows, and a depleted connection keeps reading depleted. The unknown
  classification and bulk-enable exclusion for unreporting connections were
  already in place (#2284).
