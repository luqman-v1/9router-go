package translator

import (
	"fmt"
	"strings"
	"testing"

	json "encoding/json/v2"
)

// fitToolNamesNoToolsBody is a realistic tool-free request: 12 conversation
// turns and about 5 KB of prompt, which is what the MiMo free lane forwards
// through FitToolNames before discovering there is nothing to fit.
func fitToolNamesNoToolsBody() []byte {
	var sb strings.Builder
	sb.WriteString(`{"model":"mimo-v2.6-flash","messages":[`)
	for i := range 12 {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, `{"role":"user","content":%q}`, strings.Repeat(
			"The assistant should answer the operator's question accurately and without unnecessary filler. ", 5))
	}
	sb.WriteString(`]}`)
	return []byte(sb.String())
}

func BenchmarkFitToolNamesNoToolsBody(b *testing.B) {
	body := fitToolNamesNoToolsBody()
	if err := json.Unmarshal(body, &map[string]any{}); err != nil {
		b.Fatalf("fixture body is not valid JSON: %v", err)
	}
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		got, toolMap := FitToolNames(body)
		if len(toolMap) != 0 {
			b.Fatalf("toolMap = %v, want empty", toolMap)
		}
		if string(got) != string(body) {
			b.Fatal("body changed on a tool-free request")
		}
	}
}
