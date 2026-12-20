package executor

import (
	"9router/proxy/internal/providers"
	"testing"
)

// CodeBuddy Code CLI 2.190.0 model HTTP preparation uses one message/request ID.
// The turn ID is independent. This is not a ban-prevention assertion.
func TestCodebuddyIntlREHeaders(t *testing.T) {
	body := []byte(`{"model":"glm-5.2","messages":[{"role":"user","content":"hi"}]}`)
	req := &Request{Provider: "codebuddy-intl", Body: body}
	h := codebuddyHeaders(req, &providers.ProviderConfig{BaseURL: "https://www.codebuddy.ai/v2/chat/completions"}, body)
	if h["X-Model-ID"] != "glm-5.2" {
		t.Errorf("model header=%q", h["X-Model-ID"])
	}
	if !hex32RE.MatchString(h["X-Trace-ID"]) {
		t.Errorf("trace header=%q", h["X-Trace-ID"])
	}
	if h["X-Request-ID"] != h["X-Conversation-Message-ID"] {
		t.Error("request ID must identify the message, as in CLI 2.190.0")
	}
	if h["X-Request-ID"] == h["X-Conversation-Request-ID"] {
		t.Error("turn must have an independent ID")
	}
}

func TestCodebuddyIntlREModelHeaderAbsentWithoutModel(t *testing.T) {
	h := codebuddyHeaders(&Request{Provider: "codebuddy-intl"}, nil, []byte(`{"messages":[]}`))
	if _, ok := h["X-Model-ID"]; ok {
		t.Error("must not invent model ID")
	}
}
