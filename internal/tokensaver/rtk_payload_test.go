package tokensaver

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
)

// Upstream fixtures for #2333 (decolua/9router 7f621680, companions
// 68e4d26e/7fa30cc3): the RTK normalize stage and the category filters must
// stop dropping payload lines the model needs.

// padLinesFixture mirrors the upstream 20-line unique padding block.
func padLinesFixture() string {
	lines := make([]string, 0, 20)
	for i := 0; i < 20; i++ {
		lines = append(lines, "unique output line "+strconv.Itoa(i)+" with some padding text")
	}
	return strings.Join(lines, "\n")
}

// toolRoundTrip runs one tool result through CompressMessagesWithConfig in the
// upstream toolRoundTrip shape (assistant tool_call + role:tool message) and
// returns the tool content after compression. An empty toolName omits the
// tool name entirely, like the upstream undefined spelling.
func toolRoundTrip(t *testing.T, toolName, text string) string {
	t.Helper()
	fn := map[string]any{"arguments": "{}"}
	if toolName != "" {
		fn["name"] = toolName
	}
	body := map[string]any{"messages": []any{
		map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{
			map[string]any{"id": "c1", "type": "function", "function": fn},
		}},
		map[string]any{"role": "tool", "tool_call_id": "c1", "content": text},
	}}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	out, _ := CompressMessagesWithConfig(raw, DefaultRTKConfig())
	var m struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatalf("unmarshal body: %v", err)
	}
	if len(m.Messages) != 2 {
		t.Fatalf("messages = %d, want 2", len(m.Messages))
	}
	return m.Messages[1].Content
}

// Strips ANSI CSI/OSC and trailing whitespace (upstream "strips ANSI CSI/OSC
// and trailing whitespace").
func TestNormalizeStripsANSIAndTrailingWhitespace(t *testing.T) {
	in := "\x1b[32mGREEN\x1b[0m ok\x1b]0;title\x07   \n" + padLinesFixture()
	out := normalizeToolResult(in)
	if strings.Contains(out, "\x1b") {
		t.Errorf("escape byte survived: %.60q", out)
	}
	if !strings.Contains(out, "GREEN ok") {
		t.Errorf("payload line lost: %.60q", out)
	}
	if first := strings.Split(out, "\n")[0]; first != "GREEN ok" {
		t.Errorf("first line = %q, want %q", first, "GREEN ok")
	}
}

// Keeps only the final segment of a \r progress redraw (upstream "keeps only
// the final segment of a \r progress redraw").
func TestNormalizeKeepsProgressRedrawFinalSegment(t *testing.T) {
	in := "progress 10%\rprogress 50%\rprogress 100%\n" + padLinesFixture()
	out := normalizeToolResult(in)
	if !strings.Contains(out, "progress 100%") {
		t.Errorf("final redraw segment lost: %.60q", out)
	}
	if strings.Contains(out, "progress 10%") {
		t.Errorf("superseded redraw segment kept: %.60q", out)
	}
}

// A trailing \r is a CRLF line ending, not a redraw: the line content must
// survive (upstream "turns CRLF into LF and trims trailing blanks").
func TestNormalizeCRLFKeepsLineContent(t *testing.T) {
	in := "line one   \r\nline two\r\n" + padLinesFixture()
	out := normalizeToolResult(in)
	if !strings.HasPrefix(out, "line one\nline two\n") {
		t.Fatalf("CRLF lines destroyed, head = %.60q", out)
	}
	if strings.Contains(out, "\r") {
		t.Errorf("CR survived: %.60q", out)
	}
}

// Sub-floor text is untouched (upstream "leaves sub-floor text untouched",
// NORMALIZE_MIN_CHARS = 400).
func TestNormalizeLeavesSubFloorTextUntouched(t *testing.T) {
	in := "\x1b[31mred\x1b[0m  "
	if out := normalizeToolResult(in); out != in {
		t.Errorf("sub-floor text rewritten: %q -> %q", in, out)
	}
}

// Read results are never rewritten: a later Edit may quote them byte for byte
// (upstream "never touches Read results").
func TestReadToolResultNeverTouched(t *testing.T) {
	in := "\x1b[32m" + strings.Repeat("x", 600) + "\x1b[0m"
	if out := toolRoundTrip(t, "Read", in); out != in {
		t.Errorf("Read result rewritten: %d -> %d bytes", len(in), len(out))
	}
}

// Known non-Read tool output is normalized (upstream "normalises known
// non-Read tool output").
func TestKnownToolOutputNormalized(t *testing.T) {
	pad := padLinesFixture()
	in := "\x1b[32m" + strings.ReplaceAll(pad, "\n", "\x1b[0m\n\x1b[32m") + "\x1b[0m"
	out := toolRoundTrip(t, "Bash", in)
	if strings.Contains(out, "\x1b") {
		t.Errorf("known-tool output not normalized: %.60q", out)
	}
	if !strings.Contains(out, "unique output line 19") {
		t.Errorf("payload line lost: %.60q", out)
	}
}

// A tool result with no known tool name is left untouched (upstream "does not
// normalise a tool result with no known tool name").
func TestUnknownToolResultUntouched(t *testing.T) {
	in := "\x1b[32m" + padLinesFixture() + "\x1b[0m"
	if out := toolRoundTrip(t, "", in); out != in {
		t.Errorf("unknown-tool result rewritten: %d -> %d bytes", len(in), len(out))
	}
}

// A timestamped log was misdetected as grep-shaped output upstream; the whole
// log stays untouched, ERROR line included (upstream "keeps the ERROR line of
// a timestamped log").
func TestTimestampedLogKeptVerbatim(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&sb, "2026-11-13 10:22:%02d INFO worker step %d ok\n", i, i)
	}
	sb.WriteString("2026-11-13 10:23:59 ERROR database connection refused")
	in := sb.String()
	out := CompressTextWithCommand(in, "", DefaultRTKConfig())
	if out != in {
		t.Errorf("timestamped log rewritten: %d -> %d bytes, out = %.120q", len(in), len(out), out)
	}
}

// A stack trace is the grep-misdetection class too: untouched (upstream "keeps
// the error message of a stack trace").
func TestStackTraceKeptVerbatim(t *testing.T) {
	in := strings.Join([]string{
		"TypeError: Cannot read properties of undefined (reading 'id')",
		"    at getUser (/app/src/user.js:42:17)",
		"    at main (/app/src/index.js:10:3)",
		strings.Repeat("padding ", 80),
	}, "\n")
	out := CompressTextWithCommand(in, "", DefaultRTKConfig())
	if out != in {
		t.Errorf("stack trace rewritten: %d -> %d bytes, head = %.120q", len(in), len(out), out)
	}
}

// go test -json: passing-test output is dropped but every failed-test output
// line survives verbatim, and the header counts test-level results only
// (upstream goTest filter fixtures).
func TestGoTestJSONDropsPassingOutputKeepsCounts(t *testing.T) {
	longExpected := "        expected: " + strings.Repeat("x", 180)
	longGot := "        got:      " + strings.Repeat("y", 180)
	ev := func(s string) string { return s }
	goJSON := strings.Join([]string{
		ev(`{"Action":"start","Package":"example.com/proj"}`),
		ev(`{"Action":"run","Package":"example.com/proj","Test":"TestOK"}`),
		ev(`{"Action":"output","Package":"example.com/proj","Test":"TestOK","Output":"=== RUN   TestOK\n"}`),
		ev(`{"Action":"output","Package":"example.com/proj","Test":"TestOK","Output":"--- PASS: TestOK (0.00s)\n"}`),
		ev(`{"Action":"pass","Package":"example.com/proj","Test":"TestOK","Elapsed":0}`),
		ev(`{"Action":"run","Package":"example.com/proj","Test":"TestFail"}`),
		ev(`{"Action":"output","Package":"example.com/proj","Test":"TestFail","Output":"=== RUN   TestFail\n"}`),
		ev(`{"Action":"output","Package":"example.com/proj","Test":"TestFail","Output":"    main_test.go:42: values differ\n"}`),
		ev(`{"Action":"output","Package":"example.com/proj","Test":"TestFail","Output":` + strconv.Quote(longExpected+"\n") + `}`),
		ev(`{"Action":"output","Package":"example.com/proj","Test":"TestFail","Output":` + strconv.Quote(longGot+"\n") + `}`),
		ev(`{"Action":"output","Package":"example.com/proj","Test":"TestFail","Output":"--- FAIL: TestFail (0.00s)\n"}`),
		ev(`{"Action":"fail","Package":"example.com/proj","Test":"TestFail","Elapsed":0}`),
		ev(`{"Action":"fail","Package":"example.com/proj","Elapsed":0.1}`),
	}, "\n")
	out := CompressTextWithCommand(goJSON, "go test ./...", DefaultRTKConfig())
	if !strings.Contains(out, "Go test: 1 passed, 1 failed in 1 packages") {
		t.Errorf("header = %.120q", out)
	}
	if strings.Contains(out, "--- PASS: TestOK") {
		t.Errorf("passing-test output kept")
	}
	for _, want := range []string{"main_test.go:42: values differ", strings.TrimSpace(longExpected), strings.TrimSpace(longGot), "--- FAIL: TestFail"} {
		if !strings.Contains(out, want) {
			t.Errorf("failed-test payload %q dropped, out = %.200q", want, out)
		}
	}
}

// Controls: the categories that may compress still compress their normal
// lines after the exemption port.
func TestCategoryControlsStillCompress(t *testing.T) {
	// Build progress runs still collapse, error lines still survive.
	build := strings.Repeat("Compiling crate v0.1.0\n", 20) + "error: could not compile\n"
	if out := CompressBuildOutput(build, 250); !strings.Contains(out, "more Compiling") {
		t.Errorf("build progress no longer collapses: %.120q", out)
	}
	// The pytest header is still dropped while the FAILURES section survives.
	py := "============================= test session starts =============================\n" +
		"tests/test_user.py ..F                                                   [100%]\n" +
		"================================== FAILURES ===================================\n" +
		"E       AssertionError: " + strings.Repeat("v", 300) + "\n"
	out := CompressTextWithCommand(py, "pytest", DefaultRTKConfig())
	if strings.Contains(out, "test session starts") {
		t.Errorf("pytest header no longer dropped: %.120q", out)
	}
	if !strings.Contains(out, strings.Repeat("v", 300)) {
		t.Errorf("pytest failure payload dropped")
	}
	// docker-logs stays available to its own command; only content-only
	// matching is disabled.
	logs := strings.Repeat("2026-11-13 10:20:00 INFO app started\n", 40)
	if out := CompressTextWithCommand(logs, "docker logs web", DefaultRTKConfig()); len(out) >= len(logs) {
		t.Errorf("docker logs command-scoped compression lost: %d -> %d bytes", len(logs), len(out))
	}
}
