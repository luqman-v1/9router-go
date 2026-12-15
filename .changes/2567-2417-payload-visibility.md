### 🐛 FIXES

- **fix(logs): mask a credential behind the Bearer scheme at any length
  (Refs #2417)** — OmniRoute `src/lib/logPayloads.ts` (`redactPayload`) masks
  whatever follows `Bearer ` unconditionally; this fork's bearer detector
  required a 16+ character value, so a short token (a hand-made test key, a
  truncated paste) reached the stored request-detail row and any masked body
  verbatim. `internal/guardrails/detectors.go` now masks any value behind the
  scheme and keeps the scheme label, matching the reference replacement shape.

  Payload-visibility parity map (verified on `origin/main`, not ported because
  the fork already covers it or has no seam): the visibility mode switch
  (`settings.ObservabilityMode` off / errors_only / full, read per request in
  `internal/handlers/chat/usage.go`); the body caps
  (`constants.MaxMessageContentLen` / `MaxResponseContentLen` /
  `MaxLoggedMessages` plus the per-block preview budget); inline-image
  compaction (`compactOversizedImages`, ported earlier from the same
  reference); value-shaped credential masking (the always-on
  `storedSecretEngine` seam shipped with the #2400 family); and encrypted
  reasoning never reaching the stored row at all — the message projection
  renders only text, thinking text, tool-call names, tool-result content and
  compacted image references, so `encrypted_content` has no path into it.