package chat

import (
	"context"
	jsonv2 "encoding/json/v2"
	"fmt"
	"strings"
	"testing"

	"9router/proxy/internal/translator"
)

// mbClassChatBody builds a fixed ~1MB chat request body: a long multi-turn
// conversation with tools, the shape real /v1/chat/completions traffic
// carries. Deterministic content so before/after runs measure the same input.
func mbClassChatBody() []byte {
	var sb strings.Builder
	sb.WriteString(`{"model":"mock/mock-model","stream":false,"temperature":0.7,"max_tokens":4096,"tools":[`)
	for i := 0; i < 8; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, `{"type":"function","function":{"name":"tool_%d","description":"a tool that does thing %d","parameters":{"type":"object","properties":{"q":{"type":"string"}}}}}`,
			i, i)
	}
	sb.WriteString(`],"messages":[`)
	for i := 0; ; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		var content strings.Builder
		content.WriteString(`"content":"`)
		for j := 0; j < 12; j++ {
			fmt.Fprintf(&content, "turn %d paragraph %d: the quick brown fox jumps over the lazy dog while carrying a payload of roughly sixty four bytes. ", i, j)
		}
		content.WriteString(`"`)
		fmt.Fprintf(&sb, `{"role":%q,%s}`, role, content.String())
		if sb.Len() >= 1<<20 {
			break
		}
	}
	sb.WriteString(`]}`)
	return []byte(sb.String())
}

// BenchmarkChatBodyDecodePath measures the request-path body decodes on the
// fixed MB-class body. The duplicated sub-benchmark replays the exact decode
// sequence the request path pays per attempt on origin/main: the capability
// scan decodes the body, handleSingleModel decodes it again for its rewrite,
// and the outbound OpenAI filter decodes the marshaled result a third time.
func BenchmarkChatBodyDecodePath(b *testing.B) {
	body := mbClassChatBody()
	opts := translator.FilterOptions{}
	b.Run("duplicated-decodes", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(body)))
		for i := 0; i < b.N; i++ {
			requiredCaps := DetectRequiredCapabilities(body)
			_ = requiredCaps
			var upstreamBody map[string]any
			if err := jsonv2.Unmarshal(body, &upstreamBody); err != nil {
				b.Fatal(err)
			}
			upstreamBody["model"] = "openai/gpt-4o"
			out, err := jsonv2.Marshal(upstreamBody, jsonv2.Deterministic(true))
			if err != nil {
				b.Fatal(err)
			}
			filtered, err := translator.FilterToOpenAIFormatJSON(out, opts)
			if err != nil {
				b.Fatal(err)
			}
			_ = filtered
		}
	})
	// The fixed path: one decode serves the capability scan (borrowed),
	// the single-model rewrite (taken), and the outbound filter (taken from
	// the re-stashed rewrite map). Same stages, same wire bytes.
	b.Run("shared-decode", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(body)))
		for i := 0; i < b.N; i++ {
			ctx := withChatBodyDecode(context.Background(), body)
			requiredCaps := DetectRequiredCapabilitiesMap(peekChatBodyDecode(ctx, body))
			_ = requiredCaps
			upstreamBody, ok := takeChatBodyDecode(ctx, body)
			if !ok {
				b.Fatal("capability decode not shared with the rewrite")
			}
			upstreamBody["model"] = "openai/gpt-4o"
			out, err := jsonv2.Marshal(upstreamBody, jsonv2.Deterministic(true))
			if err != nil {
				b.Fatal(err)
			}
			ctx = withChatBodyDecodeMap(ctx, out, upstreamBody)
			fm, ok := takeChatBodyDecode(ctx, out)
			if !ok {
				b.Fatal("outbound filter did not take the re-stashed rewrite map")
			}
			filtered, err := translator.FilterToOpenAIFormatJSONMap(fm, opts)
			if err != nil {
				b.Fatal(err)
			}
			if filtered == nil {
				filtered = out // unchanged: the client's bytes ride on
			}
			_ = filtered
		}
	})
}
