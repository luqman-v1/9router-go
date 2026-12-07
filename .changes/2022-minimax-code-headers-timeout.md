### fix(minimax): bound MiniMax Code response-header wait per region

Both MiniMax Code regions (`minimax-code`, `minimax-code-global`) can hold
response headers until generation finishes, which outlives the gateway's shared
response-header timeout. `MINIMAX_CODE_RESPONSE_HEADERS_TIMEOUT_MS` now bounds
the wait for those two lanes only: an unset, empty, invalid or non-positive
value falls back to the existing `FETCH_CONNECT_TIMEOUT_MS` behaviour, and the
value is clamped to the existing 30-minute ceiling. Other providers keep the
shared bound — the lane's wait rides on cloned transports, never on mutated
shared ones, so direct, proxy, strict-proxy, relay, SSRF and connection-pool
behaviour is unchanged, and the lane reuses one derived client per base client
instead of cloning per request.

- upstream parity: `decolua/9router` merged commit `3ae3a417d6`
  (`fix(minimax): configure the response header timeout for both regions`).

Verification:

```
go test -count=1 ./internal/constants/ ./internal/config/ ./internal/proxy/ ./internal/proxy/executor/   # ok
golangci-lint run --new-from-rev=$(git merge-base origin/main HEAD) ./...                                 # 0 issues
```

New cases cover both regions through plain, fallback (direct) and relay
transport chains with delayed response headers: the override honored, an
unusable value falling back to the shared wait, the shared transport left
unmutated, the strict-proxy marker and assigned proxy surviving the derived
client, and consecutive turns reusing one derived client. Reverting the
call-site change fails the sub-delay case with
`ForwardMinimaxCode err = <nil>, want a response-header timeout`.

Refs #2008