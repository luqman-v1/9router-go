package executor

import (
	"strings"
	"testing"
)

// TestSanitizeNIMBodyCoercesSchemaNumbers pins the NIM failure mode where a tool
// schema carrying a numeric constraint as a string ("maxItems": "12") is
// answered with HTTP 200 and a completely empty completion — no content, no
// tool_calls, no error — so the client sees a successful turn that said
// nothing. Upstream decolua@4bdec1c8.
//
// The assertion reads the forwarded BYTES, not a decoded value: a re-decode
// into `any` yields float64 for every number, so only the wire text shows
// whether 12 left as a number or stayed the string "12".
func TestSanitizeNIMBodyCoercesSchemaNumbers(t *testing.T) {
	raw := []byte(`{
		"model": "meta/llama-3.3-70b-instruct",
		"tools": [{
			"type": "function",
			"function": {
				"name": "search",
				"parameters": {
					"type": "object",
					"properties": {
						"limit": {"type": "integer", "minimum": "0", "maximum": "50"},
						"tags": {"type": "array", "items": {"type": "string"}, "minItems": "1", "maxItems": "12"},
						"blob": {"type": "string", "minLength": "1", "maxLength": " 64 "}
					}
				}
			}
		}]
	}`)

	got := string(sanitizeNIMBody(raw))

	for _, want := range []string{
		`"maximum":50`,
		`"minimum":0`,
		`"minItems":1`,
		`"maxItems":12`,
		`"minLength":1`,
		`"maxLength":64`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("forwarded body is missing %s\nbody: %s", want, got)
		}
	}
	if strings.Contains(got, `":\"`) {
		t.Errorf("forwarded body still carries a quoted numeric constraint: %s", got)
	}
}

// TestSanitizeNIMBodyCoercionLeavesAmbiguousValuesAlone guards the two cases a
// naive coercion would corrupt: the draft-04 booleans, and a constraint whose
// string is not a number.
func TestSanitizeNIMBodyCoercionLeavesAmbiguousValuesAlone(t *testing.T) {
	raw := []byte(`{
		"model": "meta/llama-3.3-70b-instruct",
		"tools": [{"type":"function","function":{"name":"f","parameters":{
			"type":"object",
			"properties":{"n":{"type":"number","exclusiveMinimum":true,"exclusiveMaximum":false,"multipleOf":"2","maxItems":"many"}}
		}}}]
	}`)

	got := string(sanitizeNIMBody(raw))

	for _, want := range []string{
		`"exclusiveMinimum":true`,
		`"exclusiveMaximum":false`,
		`"multipleOf":2`,
		`"maxItems":"many"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("forwarded body is missing %s\nbody: %s", want, got)
		}
	}
}

// TestSanitizeNIMBodyCleanBodyUnchanged pins the "a request that needs no
// sanitising is forwarded byte for byte" property the executor relies on.
func TestSanitizeNIMBodyCleanBodyUnchanged(t *testing.T) {
	raw := []byte(`{"model":"meta/llama-3.3-70b-instruct","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object","properties":{"n":{"type":"number","multipleOf":2}}}}}]}`)

	if got := sanitizeNIMBody(raw); string(got) != string(raw) {
		t.Errorf("clean body was rewritten:\n got %s\nwant %s", got, raw)
	}
}

// TestSanitizeNIMBodyDropsMinimaxThinking covers NIM's 422 on the `thinking`
// object for minimax models, and that the same param survives on every other
// model on the endpoint.
func TestSanitizeNIMBodyDropsMinimaxThinking(t *testing.T) {
	for _, tc := range []struct {
		model string
		want  bool
	}{
		{"minimaxai/minimax-m3.1-flash", false},
		{"MiniMaxAI/MiniMax-M3", false},
		{"meta/llama-3.3-70b-instruct", true},
	} {
		raw := []byte(`{"model":"` + tc.model + `","thinking":{"type":"enabled"},"messages":[{"role":"user","content":"hi"}]}`)
		got := string(sanitizeNIMBody(raw))
		present := strings.Contains(got, `"thinking":`)
		if present != tc.want {
			t.Errorf("%s: thinking present = %v, want %v (body %s)", tc.model, present, tc.want, got)
		}
	}
}
