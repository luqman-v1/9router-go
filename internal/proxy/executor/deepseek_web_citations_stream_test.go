package executor

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func collectStreamedContent(t *testing.T, body string) string {
	t.Helper()
	var sb strings.Builder
	for _, chunk := range readStreamedChunks(t, body) {
		if len(chunk.Choices) == 0 {
			continue
		}
		if s, ok := chunk.Choices[0].Delta["content"].(string); ok {
			sb.WriteString(s)
		}
	}
	return sb.String()
}

func TestDeepSeekStreamToClient_CitationsBeforeAndBetweenContent(t *testing.T) {
	sse := strings.Join([]string{
		`data: {"v":{"response":{"fragments":[{"type":"RESPONSE","content":"Hello"}]}}}`,
		`data: {"p":"response/search_results","v":[{"url":"https://example.com","title":"Example Doc","snippet":"s","date":"2026-01-01","cite_index":1}]}`,
		`data: {"v":{"response":{"fragments":[{"type":"RESPONSE","content":" world"}]}}}`,
		`data: {"p":"response/status","v":"FINISHED"}`,
	}, "\n\n") + "\n\n"

	recorder := httptest.NewRecorder()
	req := &Request{Ctx: t.Context(), IsStream: true}
	accumulator := newDeepSeekStreamAccumulator("deepseek-search")

	if err := deepSeekStreamToClient(recorder, req, strings.NewReader(sse), "deepseek-search", accumulator); err != nil {
		t.Fatalf("deepSeekStreamToClient() error = %v", err)
	}

	got := collectStreamedContent(t, recorder.Body.String())
	want := "Hello world\n\n[1]: [Example Doc](https://example.com)"
	if got != want {
		t.Fatalf("streamed content =\n%q\nwant:\n%q", got, want)
	}
}

func TestDeepSeekStreamToClient_ShrinkingCitationsDoesNotPanic(t *testing.T) {
	sse := strings.Join([]string{
		`data: {"v":{"response":{"fragments":[{"type":"RESPONSE","content":"Hi"}]}}}`,
		`data: {"p":"response/search_results","v":[{"url":"https://example.com/very-long-citation-url-to-advance-offset","title":"Long Cited Title","snippet":"s","date":"2026-01-01","cite_index":1}]}`,
		`data: {"p":"response/search_results","o":"BATCH","v":[{"p":"0/cite_index","v":0}]}`,
		`data: {"v":{"response":{"fragments":[{"type":"RESPONSE","content":" there"}]}}}`,
		`data: {"p":"response/status","v":"FINISHED"}`,
	}, "\n\n") + "\n\n"

	recorder := httptest.NewRecorder()
	req := &Request{Ctx: t.Context(), IsStream: true}
	accumulator := newDeepSeekStreamAccumulator("deepseek-search")

	if err := deepSeekStreamToClient(recorder, req, strings.NewReader(sse), "deepseek-search", accumulator); err != nil {
		t.Fatalf("deepSeekStreamToClient() error = %v", err)
	}

	got := collectStreamedContent(t, recorder.Body.String())
	want := "Hi there"
	if got != want {
		t.Fatalf("streamed content = %q, want %q", got, want)
	}
}
