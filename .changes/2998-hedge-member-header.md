### Fixed

- **chat**: Hedged combo members no longer share one `http.Header` map. Each raced member now owns a header map (the `comboResponseTimeout` shape) that is copied into the committed response under the race mutex only after it claims the gate, so the two forward chains can no longer mutate the same map concurrently and the loser's headers never reach the client.
