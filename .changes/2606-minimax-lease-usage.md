### feat(usage): MiniMax desktop-lease connections read usage from the broker

Upstream parity: decolua/9router@201e81fb.

- The eligibility gate already accepted `mcode-lease` connections (connections.go), but the usage fetch never borrowed the desktop app's sign-in, so a MiniMax Code lease connection answered "Usage API not implemented" even though the handler can read the account's quota.
- The usage route now borrows the lease token before `fetchProviderUsage` and injects it as the connection access token; the fetch-side half of upstream's two-gate fix.
- The borrow goes through a seam over `mcodelease.GetLeaseToken`, so the dashboard path is testable without a running desktop install; a failed borrow leaves the data untouched and the existing failure wording unchanged.
- Verified red on base (the lease borrow did not exist) and green on branch; the dashboard suite passes.
