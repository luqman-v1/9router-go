A combo no longer answers one model's 502/503/504 for every member on the same provider.

## User-visible effect

A three-model combo whose first member is a dead URL now rotates to the next member instead of returning that member's 503 within milliseconds. The same applies when the failing member shares one provider and one connection with the members after it — the common shape for a combo built from models of a single account.

## The problem

The combo loop treated a 502/503/504 from one member as a verdict on the whole account. `comboLockRetryable` parked the connection and appended it to the pass-wide `excludeIDs`, so every later member that resolved to the same provider/connection was skipped before it could be dialed. With three members on one provider, the first dead model ended the pass and the client got the first member's 503 even though the second and third would have served.

That classification is wrong for a gateway fault. A 502/503/504 names the endpoint that answered — one model route, one upstream URL, one moment — not the credential in front of it. Sibling models behind the same credential are not implicated, and the existing model cooldown already keeps the failing model out of rotation on that connection.

## The change

`isComboGatewayFault` recognizes a non-local 502/503/504 that is not a classified pre-output empty-content fault. On that shape the loop keeps the account in rotation and relies on `recordModelCooldown` plus the per-pass `tried` set to keep the failed entry out of the rest of the pass. Every other retryable error keeps its previous handling: a 429 still parks the account, a local queue refusal still only excludes the connection, and the classified pre-output 502s still take the pass-scoped exclusion.

Both combo lanes share the contract — `combo_fallback_chat.go` (`/v1/chat/completions`) and `combo_fallback_messages.go` (`/v1/messages`, `/v1/responses`).

## Tests

- `TestComboFallback_GatewayFaultKeepsSiblingModelInRotation` seeds one connection and three combo members; the first answers 503 and the second answers 200. The test fails on the base commit (`combo answered 503 instead of rotating to the healthy sibling`) and passes with the change, asserting the sibling was called, the failing model is still parked, and no account-wide cooldown was written.
- `TestIsComboGatewayFault` pins the predicate: 502/503/504 yes; 501, 429, a local refusal, and a classified `empty_content` 502 no.
- `go test ./internal/handlers/chat/` green (164s), `go vet ./internal/handlers/chat/` clean, `gofmt -s` clean.
