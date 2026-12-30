package translator

import (
	"errors"
	"strings"
	"testing"
)

// TestResponsesToChatRequestRejectsRolelessMessages pins the bridged-lane
// contract: an input item that carries no role is malformed for every upstream,
// so the gateway refuses it locally instead of forwarding an empty role and
// letting the provider reject the call. Ported from LiteLLM
// 0b1cab258843958ba93fe62a28bde2894b8fec8f.
func TestResponsesToChatRequestRejectsRolelessMessages(t *testing.T) {
	tests := []struct {
		name     string
		body     string
		wantErr  bool
		wantPara string
	}{
		{
			name:     "typed message with no role",
			body:     `{"input":[{"type":"message","content":[{"type":"input_text","text":"hi"}]}]}`,
			wantErr:  true,
			wantPara: "input[0].role",
		},
		{
			name:     "typed message with null role",
			body:     `{"input":[{"type":"message","role":null,"content":[{"type":"input_text","text":"hi"}]}]}`,
			wantErr:  true,
			wantPara: "input[0].role",
		},
		{
			name:     "typed message with empty role",
			body:     `{"input":[{"type":"message","role":"","content":[{"type":"input_text","text":"hi"}]}]}`,
			wantErr:  true,
			wantPara: "input[0].role",
		},
		{
			name:     "typeless item with content and no role",
			body:     `{"input":[{"content":[{"type":"input_text","text":"hi"}]}]}`,
			wantErr:  true,
			wantPara: "input[0].role",
		},
		{
			name:     "roleless bare item names its own index",
			body:     `{"input":[{"type":"message","role":"user","content":"ok"},{"content":"hi"},{"type":"function_call","call_id":"c1","name":"f","arguments":"{}"}]}`,
			wantErr:  true,
			wantPara: "input[1].role",
		},
		{
			name:    "valid typed message converts",
			body:    `{"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`,
			wantErr: false,
		},
		{
			name:    "droid typeless item with role converts",
			body:    `{"input":[{"role":"user","content":"hi"}]}`,
			wantErr: false,
		},
		{
			name:    "tool call and result convert",
			body:    `{"input":[{"type":"function_call","call_id":"c1","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"c1","output":"x"}]}`,
			wantErr: false,
		},
		{
			name:    "reasoning item converts",
			body:    `{"input":[{"type":"reasoning","summary":[{"type":"summary_text","text":"thinking"}]},{"type":"message","role":"user","content":"hi"}]}`,
			wantErr: false,
		},
		{
			name:    "bare string input converts",
			body:    `{"input":"hi"}`,
			wantErr: false,
		},
		{
			name:    "typeless item without content is left alone",
			body:    `{"input":[{"id":"item_1"},{"type":"message","role":"user","content":"hi"}]}`,
			wantErr: false,
		},
		{
			name:    "non-string role is not refused locally",
			body:    `{"input":[{"type":"message","role":7,"content":"hi"}]}`,
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ResponsesToChatRequest([]byte(tt.body))
			if !tt.wantErr {
				if err != nil {
					t.Fatalf("ResponsesToChatRequest() error = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("ResponsesToChatRequest() error = nil, want a refusal")
			}
			if !errors.Is(err, ErrMissingMessageRole) {
				t.Errorf("error = %v, want ErrMissingMessageRole", err)
			}
			if !strings.Contains(err.Error(), "Missing required parameter: '"+tt.wantPara+"'") {
				t.Errorf("error = %q, want it to name %s", err.Error(), tt.wantPara)
			}
		})
	}
}

// TestResponsesToChatRequestRolelessCheckStopsBeforeConversion proves the
// refusal costs nothing: no Chat body is built and no error is returned once
// the malformed item is fixed.
func TestResponsesToChatRequestRolelessCheckStopsBeforeConversion(t *testing.T) {
	malformed := `{"input":[{"type":"message","content":"hi"}]}`
	if _, err := ResponsesToChatRequest([]byte(malformed)); err == nil {
		t.Fatal("roleless message was accepted")
	}

	fixed := `{"input":[{"type":"message","role":"user","content":"hi"}]}`
	got, err := ResponsesToChatRequest([]byte(fixed))
	if err != nil {
		t.Fatalf("ResponsesToChatRequest() error = %v, want nil", err)
	}
	if !strings.Contains(string(got.Body), `"role":"user"`) {
		t.Errorf("bridged body lost the role:\n%s", got.Body)
	}
}
