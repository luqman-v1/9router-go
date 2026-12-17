package tokensaver

import (
	"strings"
	"testing"
)

// goDownloadFlood builds the fresh-tree wall of `go: downloading` lines a
// `go build`/`go mod download` prints, one distinct module per line.
func goDownloadFlood(n int) string {
	var sb strings.Builder
	for i := 0; i < n; i++ {
		sb.WriteString("go: downloading github.com/pkg/pkg" + itoa(i) + " v1." + itoa(i) + ".0\n")
	}
	return sb.String()
}

// The contract (#2666): a run of more than 10 consecutive `go: downloading`
// lines collapses into one counter line that keeps the run's last line
// visible.
func TestBuildGoFilterCollapsesDownloadRun(t *testing.T) {
	in := goDownloadFlood(60) + "github.com/aws/aws-sdk-go v1.55.5\n"
	out := CompressTextWithCommand(in, "go mod download", DefaultRTKConfig())
	if !strings.Contains(out, "... (60 modules downloaded; last: go: downloading github.com/pkg/pkg59 v1.59.0)") {
		t.Fatalf("the download run was not collapsed:\n%s", out)
	}
	if strings.Contains(out, "github.com/pkg/pkg3 v1.3.0") {
		t.Fatalf("a collapsed progress line survived:\n%s", out)
	}
	if !strings.Contains(out, "github.com/aws/aws-sdk-go v1.55.5") {
		t.Fatalf("the line after the run was dropped:\n%s", out)
	}
	if rtkBodyLineCount(out) >= rtkBodyLineCount(in) {
		t.Fatalf("the filter did not shrink the body: %d lines in, %d lines out",
			rtkBodyLineCount(in), rtkBodyLineCount(out))
	}
}

// A run of exactly 10 lines is not "beyond 10": it stays verbatim.
func TestBuildGoFilterRunAtThresholdUntouched(t *testing.T) {
	in := goDownloadFlood(10)
	out := CompressTextWithCommand(in, "go build ./...", DefaultRTKConfig())
	if out != in {
		t.Fatalf("a 10-line run was rewritten.\ninput:\n%s\noutput:\n%s", in, out)
	}
}

// Every compiler diagnostic, `# package` header and build-fail summary is
// kept verbatim while the download wall around them collapses.
func TestBuildGoFilterKeepsDiagnostics(t *testing.T) {
	in := goDownloadFlood(60) +
		"# github.com/example/api\n" +
		"./client.go:42:5: undefined: client.New\n" +
		"./client.go:44:2: import declared and not used: \"fmt\"\n" +
		"2026/12/17 10:00:00 build failed: exit status 1\n"
	out := CompressTextWithCommand(in, "go build ./...", DefaultRTKConfig())
	for _, want := range []string{
		"# github.com/example/api",
		"./client.go:42:5: undefined: client.New",
		"./client.go:44:2: import declared and not used: \"fmt\"",
		"2026/12/17 10:00:00 build failed: exit status 1",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("diagnostic line was mangled or dropped:\nwant: %q\ngot:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "... (60 modules downloaded; last: go: downloading github.com/pkg/pkg59 v1.59.0)") {
		t.Fatalf("the download run was not collapsed:\n%s", out)
	}
}

// Min-save heuristic: when the collapse saves less than 30% of the body the
// text is left untouched.
func TestBuildGoFilterMinSaveGuard(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 60; i++ {
		sb.WriteString("./pkg/pkg" + itoa(i) + "/handler.go:120:34: cannot use " + itoa(i) + " (untyped int constant) as string value in struct literal\n")
	}
	in := sb.String() + goDownloadFlood(12)
	out := CompressTextWithCommand(in, "go vet ./...", DefaultRTKConfig())
	if out != in {
		t.Fatalf("a rewrite saving under 30%% must not apply.\ninput lines: %d\noutput lines: %d",
			rtkBodyLineCount(in), rtkBodyLineCount(out))
	}
}

// Command-known lane only: the same body with an unresolvable command is
// never rewritten.
func TestBuildGoFilterCommandScoped(t *testing.T) {
	in := goDownloadFlood(60)
	if out := CompressTextWithCommand(in, "", DefaultRTKConfig()); out != in {
		t.Fatalf("content matching must not claim the body.\ninput:\n%s\noutput:\n%s", in, out)
	}
}

// The dispatch reports the filter that did the work.
func TestBuildGoFilterDispatchMetadata(t *testing.T) {
	res := CompressTextDetailedWithCommand(goDownloadFlood(60), "go mod download", DefaultRTKConfig())
	if res.MatchedFilter != "build-go" {
		t.Fatalf("MatchedFilter = %q, want build-go", res.MatchedFilter)
	}
	if res.DetectedCategory != "build" {
		t.Fatalf("DetectedCategory = %q, want build", res.DetectedCategory)
	}
	if res.SavedTokens <= 0 {
		t.Fatalf("SavedTokens = %d, want > 0", res.SavedTokens)
	}
}

// The full request path: a bash tool result produced by `go mod download`
// comes back with the download wall collapsed.
func TestBuildGoFilterRequestPath(t *testing.T) {
	got := rtkToolResult(t, "go mod download", goDownloadFlood(60))
	if !strings.Contains(got, "... (60 modules downloaded; last: go: downloading github.com/pkg/pkg59 v1.59.0)") {
		t.Fatalf("the request path did not collapse the download run:\n%s", got)
	}
}
