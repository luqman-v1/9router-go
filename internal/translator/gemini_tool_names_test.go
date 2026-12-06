package translator

import (
	"bytes"
	json "encoding/json/v2"
	"testing"
)

// emittedNames translates an OpenAI body and returns the functionCall names
// and functionResponse names, in document order.
func emittedNames(t *testing.T, body string) (calls, resps []string) {
	t.Helper()
	out, err := TranslateOpenAIToGemini([]byte(body))
	if err != nil {
		t.Fatalf("TranslateOpenAIToGemini: %v", err)
	}
	var req GeminiRequest
	if err := json.Unmarshal(out, &req); err != nil {
		t.Fatalf("unmarshal gemini request: %v", err)
	}
	for _, c := range req.Contents {
		for _, p := range c.Parts {
			if p.FunctionCall != nil {
				calls = append(calls, p.FunctionCall.Name)
			}
			if p.FunctionResponse != nil {
				resps = append(resps, p.FunctionResponse.Name)
			}
		}
	}
	return calls, resps
}

// TestTranslateOpenAIToGemini_ToolResultNamePairsWithItsCall is the Go port of
// the name-pairing half of upstream #4589. An OpenAI tool_call_id is only unique
// within its own assistant turn, so a long agent session can replay one id; the
// functionResponse must then still carry the name of the call it answers, not
// the name of the later tool that reused the id.
func TestTranslateOpenAIToGemini_ToolResultNamePairsWithItsCall(t *testing.T) {
	tests := []struct {
		name     string
		body     string
		wantCall []string
		wantResp []string
	}{
		{
			name: "repeated id across turns keeps each result on its own tool",
			body: `{"messages":[
				{"role":"assistant","tool_calls":[{"id":"call_x","type":"function","function":{"name":"edit","arguments":"{}"}}]},
				{"role":"tool","tool_call_id":"call_x","content":"1"},
				{"role":"assistant","tool_calls":[{"id":"call_x","type":"function","function":{"name":"bash","arguments":"{}"}}]},
				{"role":"tool","tool_call_id":"call_x","content":"2"}
			]}`,
			wantCall: []string{"edit", "bash"},
			wantResp: []string{"edit", "bash"},
		},
		{
			name: "repeated id within one turn",
			body: `{"messages":[
				{"role":"assistant","tool_calls":[
					{"id":"dup","type":"function","function":{"name":"one","arguments":"{}"}},
					{"id":"dup","type":"function","function":{"name":"two","arguments":"{}"}}]},
				{"role":"tool","tool_call_id":"dup","content":"1"},
				{"role":"tool","tool_call_id":"dup","content":"2"}
			]}`,
			wantCall: []string{"one", "two"},
			wantResp: []string{"one", "two"},
		},
		{
			name: "already-unique ids are unchanged",
			body: `{"messages":[
				{"role":"assistant","tool_calls":[{"id":"call_a","type":"function","function":{"name":"alpha","arguments":"{}"}}]},
				{"role":"tool","tool_call_id":"call_a","content":"1"},
				{"role":"assistant","tool_calls":[{"id":"call_b","type":"function","function":{"name":"beta","arguments":"{}"}}]},
				{"role":"tool","tool_call_id":"call_b","content":"2"}
			]}`,
			wantCall: []string{"alpha", "beta"},
			wantResp: []string{"alpha", "beta"},
		},
		{
			name: "extra result for a known id falls back to that id's tool name",
			body: `{"messages":[
				{"role":"assistant","tool_calls":[{"id":"call_z","type":"function","function":{"name":"alpha","arguments":"{}"}}]},
				{"role":"tool","tool_call_id":"call_z","content":"1"},
				{"role":"tool","tool_call_id":"call_z","content":"2"}
			]}`,
			wantCall: []string{"alpha"},
			wantResp: []string{"alpha", "alpha"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls, resps := emittedNames(t, tt.body)
			if len(calls) != len(tt.wantCall) {
				t.Fatalf("functionCall names = %v, want %v", calls, tt.wantCall)
			}
			for i := range calls {
				if calls[i] != tt.wantCall[i] {
					t.Errorf("functionCall[%d] name = %q, want %q", i, calls[i], tt.wantCall[i])
				}
			}
			if len(resps) != len(tt.wantResp) {
				t.Fatalf("functionResponse names = %v, want %v", resps, tt.wantResp)
			}
			for i := range resps {
				if resps[i] != tt.wantResp[i] {
					t.Errorf("functionResponse[%d] name = %q, want %q", i, resps[i], tt.wantResp[i])
				}
			}
		})
	}
}

// TestGeminiFinishToOpenAI is the Go port of the finish-reason residual of
// upstream #4571: both the non-stream and the streaming Gemini translator route
// through toOpenAIFinish(reason, "gemini"), which maps MAX_TOKENS to "length"
// and the blocked reasons to "content_filter" instead of a bare "stop".
func TestGeminiFinishToOpenAI(t *testing.T) {
	tests := []struct {
		reason string
		want   string
	}{
		{"STOP", "stop"},
		{"MAX_TOKENS", "length"},
		{"SAFETY", "content_filter"},
		{"RECITATION", "content_filter"},
		{"BLOCKLIST", "content_filter"},
		{"PROHIBITED_CONTENT", "content_filter"},
		{"LANGUAGE", "content_filter"},
		{"SPII", "content_filter"},
		{"IMAGE_SAFETY", "content_filter"},
		{"IMAGE_PROHIBITED_CONTENT", "content_filter"},
		{"IMAGE_RECITATION", "content_filter"},
		{"MALFORMED_FUNCTION_CALL", "stop"},
		{"UNEXPECTED_TOOL_CALL", "stop"},
		{"TOO_MANY_TOOL_CALLS", "stop"},
		{"MISSING_THOUGHT_SIGNATURE", "stop"},
		{"MALFORMED_RESPONSE", "stop"},
		{"NO_IMAGE", "stop"},
		{"IMAGE_OTHER", "stop"},
		{"CONTINUATION", "stop"},
		{"OTHER", "stop"},
		{"FINISH_REASON_UNSPECIFIED", "stop"},
		{"", "stop"},
		{"stop", "stop"},
		{"max_tokens", "length"},
		{"language", "content_filter"},
		{"image_safety", "content_filter"},
	}

	for _, tt := range tests {
		t.Run(tt.reason, func(t *testing.T) {
			if got := geminiFinishToOpenAI(tt.reason); got != tt.want {
				t.Errorf("geminiFinishToOpenAI(%q) = %q, want %q", tt.reason, got, tt.want)
			}
		})
	}
}

// translatedFinishReasons is the inert-fixture table shared by the buffered and
// streaming translated-output tests: each Gemini finishReason maps to the OpenAI
// finish_reason a client observes. CONTINUATION is included to pin that the
// mapping layer leaves it as "stop" (continuation chaining happens upstream in
// the handler, not in the translator).
var translatedFinishReasons = []struct {
	reason string
	want   string
}{
	{"STOP", "stop"},
	{"MAX_TOKENS", "length"},
	{"SAFETY", "content_filter"},
	{"LANGUAGE", "content_filter"},
	{"SPII", "content_filter"},
	{"IMAGE_SAFETY", "content_filter"},
	{"IMAGE_PROHIBITED_CONTENT", "content_filter"},
	{"IMAGE_RECITATION", "content_filter"},
	{"MALFORMED_FUNCTION_CALL", "stop"},
	{"UNEXPECTED_TOOL_CALL", "stop"},
	{"TOO_MANY_TOOL_CALLS", "stop"},
	{"MISSING_THOUGHT_SIGNATURE", "stop"},
	{"MALFORMED_RESPONSE", "stop"},
	{"NO_IMAGE", "stop"},
	{"IMAGE_OTHER", "stop"},
	{"CONTINUATION", "stop"},
}

// TestTranslateGeminiResponseToOpenAI_FinishReasons drives the buffered
// (non-stream) translator over inert Gemini fixtures and asserts the
// finish_reason a client observes.
func TestTranslateGeminiResponseToOpenAI_FinishReasons(t *testing.T) {
	for _, tt := range translatedFinishReasons {
		t.Run(tt.reason, func(t *testing.T) {
			body := []byte(`{"candidates":[{"content":{"parts":[{"text":"hi"}]},"finishReason":"` + tt.reason + `"}]}`)
			out, _, err := TranslateGeminiResponseToOpenAI(body)
			if err != nil {
				t.Fatalf("TranslateGeminiResponseToOpenAI: %v", err)
			}
			var got struct {
				Choices []struct {
					FinishReason *string `json:"finish_reason"`
				} `json:"choices"`
			}
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatalf("unmarshal openai response: %v", err)
			}
			if len(got.Choices) == 0 || got.Choices[0].FinishReason == nil {
				t.Fatalf("no finish_reason in translated output: %s", out)
			}
			if *got.Choices[0].FinishReason != tt.want {
				t.Errorf("buffered finish_reason = %q, want %q", *got.Choices[0].FinishReason, tt.want)
			}
		})
	}
}

// TestTranslateGeminiChunkToOpenAI_FinishReasons drives the streaming translator
// over inert Gemini chunks and asserts the finish_reason a client observes in
// the SSE output.
func TestTranslateGeminiChunkToOpenAI_FinishReasons(t *testing.T) {
	for _, tt := range translatedFinishReasons {
		t.Run(tt.reason, func(t *testing.T) {
			chunk := []byte(`{"candidates":[{"content":{"parts":[{"text":"hi"}]},"finishReason":"` + tt.reason + `","index":0}]}`)
			state := &GeminiStreamState{}
			out, err := TranslateGeminiChunkToOpenAI(chunk, state)
			if err != nil {
				t.Fatalf("TranslateGeminiChunkToOpenAI: %v", err)
			}
			// The chunk emits a start frame plus the finish frame; find the
			// frame that carries a non-null finish_reason.
			var finish string
			for _, line := range bytes.Split(out, []byte("\n")) {
				line = bytes.TrimSpace(line)
				if !bytes.HasPrefix(line, []byte("data: ")) {
					continue
				}
				var frame struct {
					Choices []struct {
						FinishReason *string `json:"finish_reason"`
					} `json:"choices"`
				}
				if err := json.Unmarshal(line[len("data: "):], &frame); err != nil {
					t.Fatalf("unmarshal chunk frame: %v", err)
				}
				for _, c := range frame.Choices {
					if c.FinishReason != nil {
						finish = *c.FinishReason
					}
				}
			}
			if finish != tt.want {
				t.Errorf("streaming finish_reason = %q, want %q (output %s)", finish, tt.want, out)
			}
		})
	}
}
