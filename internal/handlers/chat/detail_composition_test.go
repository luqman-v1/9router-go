package chat

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestRedactStoredDetailBytesMasksPIIAndCredential(t *testing.T) {
	t.Setenv("PII_RESPONSE_SANITIZATION", "true")
	t.Setenv("PII_RESPONSE_SANITIZATION_MODE", "redact")
	row := []byte(fmt.Sprintf(`{"connEmail":"fixture@example.com","response":{"content":%q}}`, pastedKey))
	stored, changed := redactStoredDetailBytes(row)
	var got struct {
		ConnEmail string
		Response  struct{ Content string }
	}
	if err := json.Unmarshal(stored, &got); err != nil {
		t.Fatal(err)
	}
	if !changed || got.ConnEmail != "[EMAIL_REDACTED]" || got.Response.Content != "[REDACTED]" {
		t.Error("expected both an email mask and a credential mask in the same row")
	}
}
