package chat

import (
	"fmt"
	"strings"
	"testing"

	json "encoding/json/v2"
)

// anthropicTokenFixture is a realistic Claude count_tokens body: one system
// block, 12 message turns, and 20 tool declarations.
func anthropicTokenFixture() []byte {
	systemText := strings.Repeat("The assistant follows the operator's instructions precisely and avoids unnecessary output. ", 30)
	messageText := strings.Repeat("Please summarise the remaining request details, including the tool names and parameters. ", 8)
	tool := `{"name":"tool_%s","description":"A tool for pipeline step %s","input_schema":{"type":"object","properties":{"target":{"type":"string"}}}}`

	var sb strings.Builder
	sb.WriteString(`{"model":"claude-3-5-sonnet","system":[{"type":"text","text":"`)
	sb.WriteString(systemText)
	sb.WriteString(`"}],"messages":[`)
	for i := range 12 {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, `{"role":"user","content":[{"type":"text","text":%q}]}`, messageText)
	}
	sb.WriteString(`],"tools":[`)
	for i := range 20 {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, tool, fmt.Sprint(i), fmt.Sprint(i))
	}
	sb.WriteString(`]}`)
	return []byte(sb.String())
}

func BenchmarkEstimateAnthropicTokens(b *testing.B) {
	body := anthropicTokenFixture()
	var probe any
	if err := json.Unmarshal(body, &probe); err != nil {
		b.Fatalf("fixture body is not valid JSON: %v", err)
	}
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		if got := estimateAnthropicTokens(body); got <= 0 {
			b.Fatalf("estimateAnthropicTokens(fixture) = %d, want a positive token count", got)
		}
	}
}
