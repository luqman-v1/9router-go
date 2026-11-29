### Fixed

- Guardrails `secrets` masking: bearer-token and labelled-value redactions now
  cover a base64 value's trailing `=` padding instead of leaving it in the
  forwarded request.
- Guardrails `secrets` on structured JSON: a map value is scanned together
  with its key, so `{"client_secret":"..."}` is masked by an inbound policy
  instead of passing through untouched.
- Guardrails attribution: the generic `sk-` detector no longer fires on
  `sk-ant-` and `sk-or-v1-` keys, which their own detectors claim — one key
  now produces one finding. The exclusion is gated on the provider's full
  shape, so a token that only starts like an OpenRouter key still falls
  through to the generic detector instead of matching nothing.
- Guardrails `ScanJSON` no longer panics when a JSON key itself matches a
  detector: the value is now masked from its own findings instead of being
  sliced out of the mutated `"key: value"` join at the key's original length,
  and key matches are audited rather than dropped.
- Security panel: the Secrets detector chip is covered by a live
  `web/e2e/securityPanelDetectors.test.ts` (offered, toggles, saved).