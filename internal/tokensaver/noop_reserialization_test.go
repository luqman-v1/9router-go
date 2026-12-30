package tokensaver

import (
	"strconv"
	"strings"
	"testing"
)

func TestUnrecognizedToolOutputNoopPreservesOriginalBody(t *testing.T) {
	content := strings.Repeat("repetitive log line\n", 300)
	cfg := DefaultRTKConfig()
	cfg.Deduplicate = false
	quoted := strconv.Quote(content)
	tests := []struct {
		name string
		body string
	}{
		{
			name: "OpenAI tool content string",
			body: `{ "messages" : [ { "content" : ` + quoted + `, "role" : "tool" } ] }`,
		},
		{
			name: "OpenAI tool content array",
			body: `{ "messages" : [ { "content" : [ { "text" : ` + quoted + `, "type" : "text" } ], "role" : "tool" } ] }`,
		},
		{
			name: "Responses output string",
			body: `{ "input" : [ { "output" : ` + quoted + `, "type" : "function_call_output" } ] }`,
		},
		{
			name: "Responses output array",
			body: `{ "input" : [ { "output" : [ { "text" : ` + quoted + `, "type" : "text" } ], "type" : "function_call_output" } ] }`,
		},
		{
			name: "Claude tool result text",
			body: `{ "messages" : [ { "content" : [ { "text" : ` + quoted + `, "type" : "tool_result" } ], "role" : "assistant" } ] }`,
		},
		{
			name: "Claude tool result content string",
			body: `{ "messages" : [ { "content" : [ { "content" : ` + quoted + `, "type" : "tool_result" } ], "role" : "assistant" } ] }`,
		},
		{
			name: "Claude tool result nested content array",
			body: `{ "messages" : [ { "content" : [ { "content" : [ { "text" : ` + quoted + `, "type" : "text" } ], "type" : "tool_result" } ], "role" : "assistant" } ] }`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := []byte(tt.body)
			got, changed := CompressMessagesWithConfig(body, cfg)
			if changed {
				t.Fatal("unrecognized commandless output reported a compression change")
			}
			if string(got) != string(body) {
				t.Fatalf("no-op compression re-encoded the request body:\n got %s\nwant %s", got, body)
			}
		})
	}
}
