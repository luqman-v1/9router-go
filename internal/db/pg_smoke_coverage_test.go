package db

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestPgSmokeCoversEveryIntegrationTest enforces the exhaustiveness rule
// documented in .github/workflows/pg-smoke.yml: an integration-tagged
// differential test no job names is a test nothing runs. The gap bit three
// times — #2096 found three, #2097 fixed those and wrote the rule into a
// comment, and two more tests landed after that without joining the -run
// alternation. This guard turns the comment into a check: every
// //go:build integration test function in internal/db and internal/dbmigrate
// must be named by the pg-smoke -run alternation (the only CI invocation that
// selects these packages with TEST_PG_DSN set).
func TestPgSmokeCoversEveryIntegrationTest(t *testing.T) {
	names := integrationTestNames(t, ".")
	names = append(names, integrationTestNames(t, "../dbmigrate")...)
	if len(names) == 0 {
		t.Fatal("no integration-tagged tests found; the scan is broken")
	}

	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "pg-smoke.yml"))
	if err != nil {
		t.Fatalf("read pg-smoke.yml: %v", err)
	}
	alternation := pgSmokeRunAlternation(string(raw))
	if alternation == "" {
		t.Fatal("pg-smoke.yml has no -run '...' alternation; the differential step moved — update this guard")
	}

	missing := make([]string, 0, 2)
	for _, name := range names {
		if !strings.Contains(alternation, name) {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("%d integration-tagged test(s) run in no CI job — add them to the pg-smoke -run alternation: %v", len(missing), missing)
	}
}

// integrationTestNames lists the Test functions declared in the
// //go:build integration files of dir (a package directory relative to this
// package).
func integrationTestNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	funcRe := regexp.MustCompile(`^func (Test\w+)\(`)
	names := make([]string, 0, 4)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if !integrationTagged(string(raw)) {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n") {
			if m := funcRe.FindStringSubmatch(line); m != nil {
				names = append(names, m[1])
			}
		}
	}
	return names
}

// integrationTagged reports whether the file's build constraint includes the
// integration tag. The //go:build line is the first non-blank line of the file
// (gofmt-enforced), so the scan stops at the first line that is neither blank
// nor a comment.
func integrationTagged(src string) bool {
	for _, line := range strings.Split(src, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "":
			continue
		case strings.HasPrefix(trimmed, "//go:build"):
			return strings.Contains(trimmed, "integration")
		case strings.HasPrefix(trimmed, "//"):
			continue
		default:
			return false
		}
	}
	return false
}

// pgSmokeRunAlternation extracts the test-name alternation from the workflow's
// `-run 'A|B|C'` line.
func pgSmokeRunAlternation(yml string) string {
	re := regexp.MustCompile(`-run '([^']+)'`)
	if m := re.FindStringSubmatch(yml); m != nil {
		return m[1]
	}
	return ""
}
