### fix(chat): a vendor-qualified custom-node seat reaches the node lane like a direct request

`filterAvailableComboModels` matched a combo seat against the node's
`disabledModels` row by exact string comparison on the whole tail after the
first slash. For a seat spelled `<node-prefix>/<vendor>/<model>` that tail is
vendor-qualified — the shape a custom provider node serves ad hoc — and the row
stores ids as the node published them, so the seat was silently dropped and the
combo answered 503 `all combo models are currently disabled or unavailable` in
milliseconds, with no upstream call and no per-seat log line. A direct request
for the same id never consults `disabledModels` and returned 200.

`disabledModels` is a listing-scoped row (upstream reads it only inside the
`/v1/models` builders), so the combo gate now applies it only to the canonical
single-slash `<provider>/<model>` shape and a vendor-qualified tail can never
match it. A combo seat and a direct request for the same id now resolve to the
same `ModelInfo`, while an operator's dashboard disable still removes
single-slash seats from combos.

Verified: `go test -count=1 ./internal/handlers/chat/` green, and the new
`TestComboAvailability_VendorQualifiedNodeSeatServedNotSilentlyDropped` fails on
pristine `origin/main` with the 503 body above and passes on this branch.