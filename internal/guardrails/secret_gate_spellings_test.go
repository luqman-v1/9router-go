package guardrails

import "testing"

// TestSecretGateCoversEveryLabelledSpelling walks the whole grammar of
// labelledSecretRe, not one sample per detector: the label alternatives match
// with an optional `_` or `-` separator, so `access[_-]?token` covers
// access_token, access-token AND accesstoken. The first pass of the gate
// shipped the separated and half the unseparated spellings and a
// `{"accesstoken":"..."}` payload skipped the walk entirely — a credential
// persisted in cleartext because one spelling was missing from the literals.
// Each spelling is probed twice: the detector must still fire (a future
// regex edit that stops matching fails here), and the gate must fire (a
// missing literal fails here). Adding a spelling to the regex is adding a
// row here.
func TestSecretGateCoversEveryLabelledSpelling(t *testing.T) {
	labels := []string{
		"api_key", "api-key", "apikey",
		"secret_key", "secret-key", "secretkey", "client_secret", "client-secret", "clientsecret",
		"access_key", "access-key", "accesskey",
		"access_token", "access-token", "accesstoken",
		"auth_token", "auth-token", "authtoken",
		"refresh_token", "refresh-token", "refreshtoken",
		"private_token", "private-token", "privatetoken",
		"password", "passwd",
	}
	// A value past the detector's 12-character minimum.
	const value = "abcdef1234567890"
	for _, label := range labels {
		body := `{"` + label + `":"` + value + `"}`
		if len(NewEngine([]string{"secrets"}, ActionMask).Scan(body).Findings) == 0 {
			t.Errorf("%s no longer fires labelled_secret — the regex changed, update this table", label)
			continue
		}
		if !HasSecretShape([]byte(body)) {
			t.Errorf("%s skips the gate: a stored payload this spelling carries would persist the credential in cleartext", label)
		}
	}
}
