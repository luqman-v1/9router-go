package tokensaver

import (
	"strings"
	"testing"
)

const cppSignCompare = "comparison of integer expressions of different signedness: 'int' and 'size_t' [-Wsign-compare]"

// cppWarningFlood builds n warnings that share one signature, differing only
// in file:line:col, followed by an error diagnostic and the compiler summary.
func cppWarningFlood(n int) string {
	var sb strings.Builder
	for i := 0; i < n; i++ {
		sb.WriteString("src/net/file" + itoa(i) + ".c:" + itoa(100+i) + ":34: warning: " + cppSignCompare + "\n")
	}
	sb.WriteString("src/main.c:10:5: error: expected ';' before 'return'\n")
	sb.WriteString(itoa(n) + " warnings generated.\n")
	return sb.String()
}

// The contract (#2667): the first occurrence of a warning signature stays
// verbatim, later occurrences fold into one counter line, errors and the
// summary are untouched.
func TestBuildCppFilterDedupesRepeatedSignatures(t *testing.T) {
	in := cppWarningFlood(20)
	out := CompressTextWithCommand(in, "gcc -O2 -c src/net/conn.c", DefaultRTKConfig())
	if !strings.Contains(out, "src/net/file0.c:100:34: warning: "+cppSignCompare) {
		t.Fatalf("the first occurrence was mangled or dropped:\n%s", out)
	}
	if !strings.Contains(out, "... (warning ×19: "+cppSignCompare+")") {
		t.Fatalf("the signature counter is missing or wrong:\n%s", out)
	}
	if strings.Contains(out, "src/net/file5.c:105:34") {
		t.Fatalf("a folded occurrence survived:\n%s", out)
	}
	if !strings.Contains(out, "src/main.c:10:5: error: expected ';' before 'return'") {
		t.Fatalf("the error diagnostic was dropped:\n%s", out)
	}
	if !strings.Contains(out, "20 warnings generated.") {
		t.Fatalf("the compiler summary was dropped:\n%s", out)
	}
	if rtkBodyLineCount(out) >= rtkBodyLineCount(in) {
		t.Fatalf("the filter did not shrink the body: %d lines in, %d lines out",
			rtkBodyLineCount(in), rtkBodyLineCount(out))
	}
}

// Sub-threshold: fewer than 20 warning lines passes through untouched.
func TestBuildCppFilterSubThresholdUntouched(t *testing.T) {
	in := cppWarningFlood(19)
	out := CompressTextWithCommand(in, "clang++ -std=c++17 -c main.cpp", DefaultRTKConfig())
	if out != in {
		t.Fatalf("a 19-warning body was rewritten.\ninput:\n%s\noutput:\n%s", in, out)
	}
}

// Distinct signatures each keep their own first occurrence and get their own
// counter.
func TestBuildCppFilterDistinctSignaturesKept(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 15; i++ {
		sb.WriteString("src/a.c:" + itoa(i) + ":1: warning: " + cppSignCompare + "\n")
	}
	for i := 0; i < 15; i++ {
		sb.WriteString("src/b.c:" + itoa(i) + ":1: warning: format '%d' expects argument of type 'int' [-Wformat=]\n")
	}
	sb.WriteString("src/main.c:1:1: error: unknown type name 'Foo'\n")
	sb.WriteString("/usr/bin/ld: main.o: in function `main': undefined reference to 'Foo'\n")
	sb.WriteString("30 warnings generated.\n")
	in := sb.String()
	out := CompressTextWithCommand(in, "cc -c main.c", DefaultRTKConfig())
	if !strings.Contains(out, "src/a.c:0:1: warning: "+cppSignCompare) {
		t.Fatalf("the first signature's first occurrence was dropped:\n%s", out)
	}
	if !strings.Contains(out, "src/b.c:0:1: warning: format '%d' expects argument of type 'int' [-Wformat=]") {
		t.Fatalf("the second signature's first occurrence was dropped:\n%s", out)
	}
	if !strings.Contains(out, "... (warning ×14: "+cppSignCompare+")") {
		t.Fatalf("the first signature's counter is missing or wrong:\n%s", out)
	}
	if !strings.Contains(out, "... (warning ×14: format '%d' expects argument of type 'int' [-Wformat=])") {
		t.Fatalf("the second signature's counter is missing or wrong:\n%s", out)
	}
	if !strings.Contains(out, "undefined reference to 'Foo'") {
		t.Fatalf("the linker error was dropped:\n%s", out)
	}
}

// Min-save heuristic: when the fold saves less than 30% of the body the text
// is left untouched.
func TestBuildCppFilterMinSaveGuard(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 120; i++ {
		sb.WriteString("src/keep" + itoa(i) + ".c:1:1: error: expected declaration or statement at end of input — " + strings.Repeat("context ", 6) + itoa(i) + "\n")
	}
	sb.WriteString(cppWarningFlood(20))
	in := sb.String()
	out := CompressTextWithCommand(in, "gcc -c main.c", DefaultRTKConfig())
	if out != in {
		t.Fatalf("a rewrite saving under 30%% must not apply.\ninput lines: %d\noutput lines: %d",
			rtkBodyLineCount(in), rtkBodyLineCount(out))
	}
}

// Command-known lane only: the same body with an unresolvable command is
// never rewritten.
func TestBuildCppFilterCommandScoped(t *testing.T) {
	in := cppWarningFlood(20)
	if out := CompressTextWithCommand(in, "", DefaultRTKConfig()); out != in {
		t.Fatalf("content matching must not claim the body.\ninput:\n%s\noutput:\n%s", in, out)
	}
}

// The dispatch reports the filter that did the work.
func TestBuildCppFilterDispatchMetadata(t *testing.T) {
	res := CompressTextDetailedWithCommand(cppWarningFlood(20), "gcc -O2 -c foo.c", DefaultRTKConfig())
	if res.MatchedFilter != "build-cpp" {
		t.Fatalf("MatchedFilter = %q, want build-cpp", res.MatchedFilter)
	}
	if res.DetectedCategory != "build" {
		t.Fatalf("DetectedCategory = %q, want build", res.DetectedCategory)
	}
}

// The full request path: a bash tool result produced by a gcc invocation has
// its repeated warning signatures folded.
func TestBuildCppFilterRequestPath(t *testing.T) {
	got := rtkToolResult(t, "gcc -O2 -c src/net/conn.c", cppWarningFlood(20))
	if !strings.Contains(got, "... (warning ×19: "+cppSignCompare+")") {
		t.Fatalf("the request path did not fold the warning signatures:\n%s", got)
	}
}
