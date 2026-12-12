package tokensaver

import (
	"strconv"
	"strings"
	"testing"
)

// RED proofs for #2158 (upstream decolua/9router 7fa30cc3 + 68e4d26e +
// 590f766b + fbd1af41 + 7f621680): lossy RTK filters must not drop content the
// model needs.

func bigPytestOutput() string {
	var sb strings.Builder
	sb.WriteString("============================= test session starts =============================\n")
	sb.WriteString("platform linux -- Python 3.12.0, pytest-8.0.0\ncollected 300 items\n\n")
	for i := 0; i < 200; i++ {
		sb.WriteString("tests/test_mod.py ..                                                       [ 50%]\n")
	}
	sb.WriteString("\n================================== FAILURES ===================================\n")
	sb.WriteString("______________________________ test_critical ______________________________\n")
	sb.WriteString("    def test_critical():\n>       assert compute() == 42\n")
	sb.WriteString("E       AssertionError: expected a very long value " + strings.Repeat("x", 200) + "\n")
	sb.WriteString("tests/test_mod.py:99: AssertionError\n")
	sb.WriteString("=========================== short test summary info ===========================\n")
	sb.WriteString("FAILED tests/test_mod.py::test_critical - AssertionError\n")
	sb.WriteString("========================= 1 failed, 299 passed in 0.42s =========================\n")
	return sb.String()
}

// Pytest FAILURES section must survive verbatim and uncapped — the old
// test-pytest filter capped at 160 lines head/tail and dropped the assertion.
func TestPytestFailuresKeptVerbatim(t *testing.T) {
	in := bigPytestOutput()
	out := CompressTextWithCommand(in, "pytest", DefaultRTKConfig())
	if !strings.Contains(out, "FAILURES") {
		t.Fatalf("FAILURES section dropped entirely, out = %.200q", out)
	}
	if !strings.Contains(out, strings.Repeat("x", 200)) {
		t.Errorf("long assertion line was truncated/dropped, out tail = %.200q", out[max(0, len(out)-200):])
	}
	if !strings.Contains(out, "FAILED tests/test_mod.py::test_critical") {
		t.Errorf("FAILED summary line dropped, out tail = %.200q", out[max(0, len(out)-200):])
	}
}

// A BOM prefix must not hide the pytest banner from detection (fbd1af41).
func TestPytestBOMStillDetected(t *testing.T) {
	in := "\ufeff" + bigPytestOutput()
	out := CompressTextWithCommand(in, "pytest", DefaultRTKConfig())
	if !strings.Contains(out, strings.Repeat("x", 200)) {
		t.Errorf("BOM hid the failure section, out tail = %.200q", out[max(0, len(out)-200):])
	}
}

// ANSI escapes inside the FAILURES section are stripped, content kept.
func TestPytestANSIStrippedFailureKept(t *testing.T) {
	in := "=== test session starts ===\n\x1b[31m================================== FAILURES ===================================\x1b[0m\n" +
		"E       AssertionError: \x1b[1mboom\x1b[0m " + strings.Repeat("y", 120) + "\n" +
		"========================= 1 failed in 0.42s =========================\n"
	out := CompressTextWithCommand(in, "pytest", DefaultRTKConfig())
	if strings.Contains(out, "\x1b[") {
		t.Errorf("ANSI escapes survived, out = %q", out)
	}
	if !strings.Contains(out, strings.Repeat("y", 120)) {
		t.Errorf("failure line dropped, out = %.200q", out)
	}
}

// go test output: every failed-test line verbatim, no 160-line cap.
func TestGoTestFailuresKeptVerbatim(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 100; i++ {
		sb.WriteString("=== RUN   TestOK" + itoa(i) + "\n--- PASS: TestOK" + itoa(i) + " (0.00s)\n")
	}
	sb.WriteString("=== RUN   TestFail\n--- FAIL: TestFail (0.00s)\n")
	sb.WriteString("    main_test.go:42: values differ\n")
	sb.WriteString("        expected: " + strings.Repeat("x", 180) + "\n")
	sb.WriteString("        got:      " + strings.Repeat("y", 180) + "\n")
	sb.WriteString("FAIL\t./pkg\t0.1s\n")
	in := sb.String()
	out := CompressTextWithCommand(in, "go test ./...", DefaultRTKConfig())
	if !strings.Contains(out, "main_test.go:42: values differ") {
		t.Errorf("failure line dropped, out = %.300q", out)
	}
	if !strings.Contains(out, strings.Repeat("x", 180)) || !strings.Contains(out, strings.Repeat("y", 180)) {
		t.Errorf("long diff lines dropped, out = %.300q", out)
	}
	if !strings.Contains(out, "FAIL\t./pkg") {
		t.Errorf("package FAIL line dropped, out = %.300q", out)
	}
}

// Build output: unrecognized lines are never dropped (7fa30cc3 buildOutput).
func TestBuildOutputKeepsUnrecognizedLines(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 300; i++ {
		sb.WriteString("Compiling crate" + itoa(i) + " v0.1.0\n")
	}
	sb.WriteString("Step 7: custom pipeline note the model must see\n")
	sb.WriteString("make: *** [Makefile:10: all] Error 1\n")
	in := sb.String()
	out := CompressTextWithCommand(in, "make", DefaultRTKConfig())
	if !strings.Contains(out, "Step 7: custom pipeline note") {
		t.Errorf("unrecognized line dropped, out = %.300q", out)
	}
	if !strings.Contains(out, "make: *** [Makefile:10: all] Error 1") {
		t.Errorf("error line dropped, out = %.300q", out)
	}
}

// git-diff / git-log / grep / tree / smart-truncate are DISABLED_FILTERS
// upstream: content that matches them is left untouched, no fallthrough.
func TestLossyFiltersDisabled(t *testing.T) {
	diff := "diff --git a/f b/f\n"
	for i := 0; i < GitDiffMaxLines+50; i++ {
		diff += "+line " + itoa(i) + "\n"
	}
	if out := CompressText(diff); out != diff {
		t.Errorf("git-diff was truncated: len %d -> %d", len(diff), len(out))
	}
	log := ""
	for i := 0; i < GitLogMaxLines+50; i++ {
		log += itoa(1000000+i) + "abcdef commit " + itoa(i) + "\n"
	}
	// git-log shape needs a hex-ish first line
	log = "abcdef1234567890 commit msg\n" + log
	if out := CompressText(log); out != log {
		t.Errorf("git-log was truncated: len %d -> %d", len(log), len(out))
	}
	// smart-truncate shape: >= SmartTruncMin plain lines, no other shape
	plain := ""
	for i := 0; i < SmartTruncMin+10; i++ {
		plain += "plain output line " + itoa(i) + "\n"
	}
	if out := CompressText(plain); out != plain {
		t.Errorf("smart-truncate fallthrough still truncates: len %d -> %d", len(plain), len(out))
	}
}

// Padded numbered lines are not git-status porcelain (590f766b): the status
// compressor must return them untouched instead of passing them through a
// filter that could fabricate a clean status.
func TestGitStatusPaddedNumberedUntouched(t *testing.T) {
	in := "   1\tfoo.go\n   2\tbar.go\n  10\tbaz.go\n"
	if out := CompressGitStatus(in); out != in {
		t.Errorf("padded numbered input rewritten: %q -> %q", in, out)
	}
}

// Read-family tools are exempt from compression (7f621680) so a later Edit
// still matches the bytes on disk.
func TestReadFileToolExempt(t *testing.T) {
	content := "diff --git a/f b/f\n"
	for i := 0; i < GitDiffMaxLines+50; i++ {
		content += "+line " + itoa(i) + "\n"
	}
	body := `{"messages":[{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"f\"}"}}]},{"role":"tool","tool_call_id":"c1","content":` + strconv.Quote(content) + `}]}`
	out, changed := CompressMessagesWithConfig([]byte(body), DefaultRTKConfig())
	if changed {
		t.Errorf("read_file output was compressed: %.120q", out)
	}
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}
