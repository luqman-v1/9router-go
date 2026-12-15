### ✨ FEATURES

- **feat(logs): opt-in PII sanitization for stored payloads (Closes #2418)** —
  the detection/redaction contract from OmniRoute `src/lib/piiSanitizer.ts`
  (operator behavior, not an upstream parity claim):

  - Classes and their replacement shapes: `[EMAIL_REDACTED]`,
    `[SSN_REDACTED]`, `[CC_REDACTED]`, `[PHONE_REDACTED]`, `[CPF_REDACTED]`,
    `[CNPJ_REDACTED]`, `[IP_REDACTED]`, `[IBAN_REDACTED]`,
    `[ID_NIK_REDACTED]`, `[AWS_KEY_REDACTED]`, `[API_KEY_REDACTED]`. The
    patterns this repository already compiles for a class (email, card with its
    Luhn gate, IBAN with the mod-97 test, NIK, IPv4, AWS key id) are reused
    verbatim instead of growing a second spelling.
  - Off by default: `PII_RESPONSE_SANITIZATION=true` switches it on and
    `PII_RESPONSE_SANITIZATION_MODE=redact|warn|off` picks the disposition
    (default `redact`; `warn` stores the payload untouched and logs the classes
    found; `block` is a response-path action with no meaning for a stored row,
    so it parses and behaves as `redact`).
  - Zero-width and invisible formatting characters are stripped before
    scanning, so an address written as `bil\u200bling@acme.com` cannot hide
    behind them.
  - `internal/handlers/chat/stored_pii.go` wires the pass into the two stored
    request-detail entry points (`redactStoredSecrets` and
    `redactStoredDetailBytes`), beside the always-on credential masking shipped
    with the #2400 family, so one seam does all of the masking and the PII walk
    runs before the secret-shape gate — a row with no credential shape can
    still carry a personal address.

  Not ported from the reference, with the reason: the per-type DB selection and
  custom operator rules (this fork's stored-log redaction is env-configured,
  not policy-configured), the detection-stat counters, and the GDPR/POPIA
  national-id classes beyond IBAN and NIK (ES DNI, IT codice fiscale, PL PESEL,
  NL BSN, DE Steuer-ID, SE personnummer, ZA id, EU VAT) — each carries its own
  checksum validator and this gateway's traffic is not shaped like those
  jurisdictions; the reference's own selection is jurisdiction-specific.