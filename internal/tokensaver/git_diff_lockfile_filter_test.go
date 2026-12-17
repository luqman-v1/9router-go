package tokensaver

import (
	"fmt"
	"strings"
	"testing"
)

// A mixed diff: one lockfile hunk with 200 body lines, one source file whose
// hunks are the signal the model actually needs.
func lockfileDiffFixture() string {
	var b strings.Builder
	b.WriteString("diff --git a/package-lock.json b/package-lock.json\n")
	b.WriteString("index 1111111..2222222 100644\n")
	b.WriteString("--- a/package-lock.json\n")
	b.WriteString("+++ b/package-lock.json\n")
	b.WriteString("@@ -100,201 +100,201 @@\n")
	for i := 0; i < 100; i++ {
		fmt.Fprintf(&b, "-        \"version\": \"1.2.%d\",\n", i)
		fmt.Fprintf(&b, "+        \"version\": \"1.3.%d\",\n", i)
	}
	b.WriteString("diff --git a/src/index.ts b/src/index.ts\n")
	b.WriteString("index 3333333..4444444 100644\n")
	b.WriteString("--- a/src/index.ts\n")
	b.WriteString("+++ b/src/index.ts\n")
	b.WriteString("@@ -12,6 +12,7 @@\n")
	b.WriteString(" import { old } from \"./old\"\n")
	b.WriteString("+import { newClient } from \"./client\"\n")
	b.WriteString(" export function main() {\n")
	b.WriteString("-  old()\n")
	b.WriteString("+  newClient().run()\n")
	b.WriteString(" }\n")
	return b.String()
}

func TestGitDiffLockfileCollapsesBigLockfileHunks(t *testing.T) {
	in := lockfileDiffFixture()
	got, changed := collapseGitDiffLockfile(in)
	if !changed {
		t.Fatal("the 200-line lockfile hunk was not collapsed")
	}
	if !strings.Contains(got, "... (lockfile: +100 −100 lines elided)") {
		t.Fatalf("the hunk counter is missing:\n%s", truncateForMessage(got))
	}
	if strings.Contains(got, "\"version\": \"1.2.") {
		t.Fatal("lockfile body lines survived the collapse")
	}
	for _, want := range []string{
		"diff --git a/package-lock.json b/package-lock.json",
		"@@ -100,201 +100,201 @@",
		"diff --git a/src/index.ts b/src/index.ts",
		"@@ -12,6 +12,7 @@",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("a kept line was dropped: %q\n%s", want, truncateForMessage(got))
		}
	}
	if !strings.Contains(got, "+import { newClient } from \"./client\"") {
		t.Fatal("the source hunk was mangled")
	}
}

// Hunks at or under 20 body lines pass through untouched.
func TestGitDiffLockfileSmallHunkUntouched(t *testing.T) {
	var b strings.Builder
	b.WriteString("diff --git a/go.sum b/go.sum\n")
	b.WriteString("index 1111111..2222222 100644\n")
	b.WriteString("--- a/go.sum\n")
	b.WriteString("+++ b/go.sum\n")
	b.WriteString("@@ -1,11 +1,11 @@\n")
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&b, "+cloud.google.com/go/compute v0.%d.0 h1:abc%d=\n", i, i)
	}
	in := b.String()
	got, changed := collapseGitDiffLockfile(in)
	if changed || got != in {
		t.Fatalf("a 10-line hunk must pass through untouched:\n%s", truncateForMessage(got))
	}
}

// A diff with no lockfile hunks is byte-identical.
func TestGitDiffLockfileNoOpWithoutLockfiles(t *testing.T) {
	in := "diff --git a/a.go b/a.go\n" +
		"index 1111111..2222222 100644\n" +
		"--- a/a.go\n" +
		"+++ b/a.go\n" +
		"@@ -1,2 +1,2 @@\n" +
		"-old\n" +
		"+new\n"
	got, changed := collapseGitDiffLockfile(in)
	if changed || got != in {
		t.Fatalf("a lockfile-free diff was rewritten:\n%s", truncateForMessage(got))
	}
}

// The command-known lane: git diff and git show both collapse the lockfile
// hunk and keep the source hunks, composing with git-diff.json's metadata
// drop.
func TestGitDiffLockfileCommandLane(t *testing.T) {
	cfg := DefaultRTKConfig()
	for _, command := range []string{"git diff", "git show"} {
		got := CompressTextWithCommand(lockfileDiffFixture(), command, cfg)
		if !strings.Contains(got, "lockfile: +100 −100 lines elided") {
			t.Fatalf("%s: the hunk counter is missing:\n%s", command, truncateForMessage(got))
		}
		if strings.Contains(got, "\"version\": \"1.2.") {
			t.Fatalf("%s: lockfile body lines survived the pipeline", command)
		}
		if !strings.Contains(got, "+import { newClient } from \"./client\"") {
			t.Fatalf("%s: the source hunk line was lost", command)
		}
		if !strings.Contains(got, "@@ -12,6 +12,7 @@") {
			t.Fatalf("%s: the source hunk header was lost", command)
		}
	}
}

// The per-filter toggle disables the collapse.
func TestGitDiffLockfileToggleOff(t *testing.T) {
	cfg := DefaultRTKConfig()
	cfg.Filters = map[string]bool{"git-diff-lockfile": false}
	got := CompressTextWithCommand(lockfileDiffFixture(), "git diff", cfg)
	if strings.Contains(got, "lockfile:") {
		t.Fatalf("rtkFilters[git-diff-lockfile]=false did not disable the collapse:\n%s", truncateForMessage(got))
	}
}
