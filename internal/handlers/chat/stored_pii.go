package chat

// Stored-payload PII redaction wiring.
//
// The credential masking that already lives on this path
// (internal/handlers/chat/request_detail_redaction.go, the seam shipped with
// the #2400 family) decides what the gateway keeps about a credential. This
// file adds the opt-in PII pass beside it — same two entry points, same
// "runs only when a row will be written" discipline — so one seam does all of
// the masking and no second path exists to drift from it.

import (
	json "encoding/json/v2"
	"strings"

	"9router/proxy/internal/guardrails"
	"9router/proxy/internal/log"
)

// redactStoredPIIFields applies the opt-in PII pass to one already-compacted
// payload and reports what it found. It returns the input unchanged when the
// pass is off — the default — so a payload with no PII pays nothing but the
// scan.
func redactStoredPIIFields(v any) any {
	redacted, changed, classes := guardrails.RedactStoredPII(v)
	logStoredPIIFindings(classes)
	if !changed {
		return v
	}
	return redacted
}

// redactStoredPIIRow runs the opt-in PII pass over a marshaled detail row and
// returns the rewritten bytes when it replaced something.
//
// It runs before the secret-shape gate on purpose: a row with no credential
// shape can still carry a personal address, and the gate would otherwise skip
// the decode (and with it the PII walk) for exactly the rows that need it. The
// decode and re-marshal happen only while the pass is enabled.
func redactStoredPIIRow(row []byte) ([]byte, bool) {
	if !guardrails.StoredPIIRedactionEnabled() {
		return row, false
	}
	var generic map[string]any
	if err := json.Unmarshal(row, &generic); err != nil {
		return row, false
	}
	redacted, changed, classes := guardrails.RedactStoredPII(generic)
	logStoredPIIFindings(classes)
	if !changed {
		return row, false
	}
	out, err := json.Marshal(redacted)
	if err != nil {
		return row, false
	}
	return out, true
}

// logStoredPIIFindings reports the classes the pass found. In warn mode this
// is the only observable effect — the payload is stored untouched — and in
// redact mode it is the audit line that says which class replaced a value.
func logStoredPIIFindings(classes []string) {
	if len(classes) == 0 {
		return
	}
	log.Warn("usage", "stored request detail carries PII",
		"mode", guardrails.StoredPIIMode(), "classes", strings.Join(classes, ","))
}
