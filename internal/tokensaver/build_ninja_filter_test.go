package tokensaver

import (
	"strings"
	"testing"
)

// ninjaProgressRun builds n `[N/M]` progress lines numbered from from.
func ninjaProgressRun(from, to, total int) string {
	var sb strings.Builder
	for i := from; i <= to; i++ {
		sb.WriteString("[" + itoa(i) + "/" + itoa(total) + "] Building CXX object CMakeFiles/foo.dir/src/file" + itoa(i) + ".cpp.o\n")
	}
	return sb.String()
}

// The contract (#2668): a progress run longer than 20 lines collapses to its
// first line, one counter line, and its last line.
func TestBuildNinjaFilterCollapsesProgressFlood(t *testing.T) {
	in := ninjaProgressRun(12, 41, 4821)
	out := CompressTextWithCommand(in, "ninja -C build", DefaultRTKConfig())
	if !strings.Contains(out, "... (progress: 12 → 41 of 4821 steps)") {
		t.Fatalf("the progress counter is missing or wrong:\n%s", out)
	}
	if strings.Contains(out, "[30/4821]") {
		t.Fatalf("a collapsed progress line survived:\n%s", out)
	}
	if !strings.Contains(out, "[12/4821] Building CXX object CMakeFiles/foo.dir/src/file12.cpp.o") {
		t.Fatalf("the run's first line was dropped:\n%s", out)
	}
	if !strings.Contains(out, "[41/4821] Building CXX object CMakeFiles/foo.dir/src/file41.cpp.o") {
		t.Fatalf("the run's last line was dropped:\n%s", out)
	}
	if rtkBodyLineCount(out) != 3 {
		t.Fatalf("a 30-line run should come back as 3 lines, got %d:\n%s", rtkBodyLineCount(out), out)
	}
}

// A FAILED: block in the middle of a flood survives verbatim and keeps its
// position between the two collapsed runs.
func TestBuildNinjaFilterKeepsFailureBlockPosition(t *testing.T) {
	in := ninjaProgressRun(1, 25, 4821) +
		"FAILED: CXX object CMakeFiles/foo.dir/src/broken.cpp.o\n" +
		"src/broken.cpp:9:3: error: use of undeclared identifier 'bar'\n" +
		ninjaProgressRun(26, 50, 4821) +
		"ninja: build stopped: subcommand failed.\n"
	out := CompressTextWithCommand(in, "ninja -C build", DefaultRTKConfig())
	first := strings.Index(out, "... (progress: 1 → 25 of 4821 steps)")
	failed := strings.Index(out, "FAILED: CXX object CMakeFiles/foo.dir/src/broken.cpp.o")
	errLine := strings.Index(out, "src/broken.cpp:9:3: error: use of undeclared identifier 'bar'")
	second := strings.Index(out, "... (progress: 26 → 50 of 4821 steps)")
	stopped := strings.Index(out, "ninja: build stopped: subcommand failed.")
	for name, idx := range map[string]int{
		"first run counter":  first,
		"FAILED block":       failed,
		"error diagnostic":   errLine,
		"second run counter": second,
		"build-stopped line": stopped,
	} {
		if idx < 0 {
			t.Fatalf("%s is missing from the output:\n%s", name, out)
		}
	}
	if first >= failed || failed >= errLine || errLine >= second || second >= stopped {
		t.Fatalf("the failure block lost its position context:\n%s", out)
	}
}

// A run of exactly 20 lines does not exceed the threshold: byte-identical.
func TestBuildNinjaFilterShortRunUntouched(t *testing.T) {
	in := ninjaProgressRun(1, 20, 4821)
	out := CompressTextWithCommand(in, "ninja -C build", DefaultRTKConfig())
	if out != in {
		t.Fatalf("a 20-line run was rewritten.\ninput:\n%s\noutput:\n%s", in, out)
	}
}

// The `cmake --build` driver is in scope too.
func TestBuildNinjaFilterCmakeBuildCommand(t *testing.T) {
	in := ninjaProgressRun(1, 30, 500)
	out := CompressTextWithCommand(in, "cmake --build build --config Release", DefaultRTKConfig())
	if !strings.Contains(out, "... (progress: 1 → 30 of 500 steps)") {
		t.Fatalf("cmake --build output was not collapsed:\n%s", out)
	}
}

// Command-known lane only: the same body with an unresolvable command is
// never rewritten.
func TestBuildNinjaFilterCommandScoped(t *testing.T) {
	in := ninjaProgressRun(1, 40, 4821)
	if out := CompressTextWithCommand(in, "", DefaultRTKConfig()); out != in {
		t.Fatalf("content matching must not claim the body.\ninput:\n%s\noutput:\n%s", in, out)
	}
}

// The dispatch reports the filter that did the work.
func TestBuildNinjaFilterDispatchMetadata(t *testing.T) {
	res := CompressTextDetailedWithCommand(ninjaProgressRun(1, 30, 500), "ninja -C build", DefaultRTKConfig())
	if res.MatchedFilter != "build-ninja" {
		t.Fatalf("MatchedFilter = %q, want build-ninja", res.MatchedFilter)
	}
	if res.DetectedCategory != "build" {
		t.Fatalf("DetectedCategory = %q, want build", res.DetectedCategory)
	}
}

// The full request path: a bash tool result produced by `ninja -C build` has
// its progress flood collapsed around the failure.
func TestBuildNinjaFilterRequestPath(t *testing.T) {
	in := ninjaProgressRun(1, 25, 4821) +
		"FAILED: CXX object CMakeFiles/foo.dir/src/broken.cpp.o\n" +
		"src/broken.cpp:9:3: error: use of undeclared identifier 'bar'\n" +
		"ninja: build stopped: subcommand failed.\n"
	got := rtkToolResult(t, "ninja -C build", in)
	if !strings.Contains(got, "... (progress: 1 → 25 of 4821 steps)") {
		t.Fatalf("the request path did not collapse the progress run:\n%s", got)
	}
	if !strings.Contains(got, "ninja: build stopped: subcommand failed.") {
		t.Fatalf("the build-stopped summary was dropped:\n%s", got)
	}
}
