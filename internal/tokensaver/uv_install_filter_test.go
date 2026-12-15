package tokensaver

import (
	"strings"
	"testing"
)

// Real `uv pip install requests` output captured on this host: the resolved
// requirements summary is the payload, the per-package "+ pkg==ver" progress
// lines are the noise.
const uvInstallFixture = "Using Python 3.14.6 environment at: v3\n" +
	"Resolved 24 packages in 428ms\n" +
	"Prepared 3 packages in 176ms\n" +
	"Installed 24 packages in 104ms\n" +
	" + beautifulsoup4==4.15.0\n" +
	" + blinker==1.9.0\n" +
	" + certifi==2026.11.20\n" +
	" + charset-normalizer==3.5.3\n" +
	" + click==8.5.1\n" +
	" + flask==3.1.3\n" +
	" + idna==3.22\n" +
	" + iniconfig==2.3.1\n" +
	" + itsdangerous==2.2.0\n" +
	" + jinja2==3.1.6\n" +
	" + markdown-it-py==4.3.0\n" +
	" + markupsafe==3.0.4\n" +
	" + mdurl==0.1.2\n" +
	" + numpy==2.5.5\n" +
	" + packaging==26.4\n" +
	" + pluggy==1.7.0\n" +
	" + pygments==2.21.0\n" +
	" + pytest==9.2.0\n" +
	" + requests==2.34.2\n" +
	" + rich==15.0.0\n" +
	" + soupsieve==4.1.5\n" +
	" + typing-extensions==4.16.0\n" +
	" + urllib3==2.8.0\n" +
	" + werkzeug==3.1.9\n"

// Real `uv pip install` resolution failure captured on this host.
const uvErrorFixture = "error: No solution found when resolving dependencies\n" +
	"  cause: Because definitely-not-a-real-package-xyz was not found in the package registry and you require definitely-not-a-real-package-xyz, we can conclude that your requirements are unsatisfiable.\n"

func TestUvInstallFilterKeepsResolvedSummary(t *testing.T) {
	got := rtkToolResult(t, "uv pip install requests", uvInstallFixture)

	if !strings.Contains(got, "Installed 24 packages in 104ms") {
		t.Fatalf("the resolved-requirements summary was dropped, losing the payload:\ngot:\n%s", got)
	}
	for _, noise := range []string{" + certifi==", " + requests==", "Creating virtual environment"} {
		if strings.Contains(got, noise) {
			t.Fatalf("progress noise survived: %q\ngot:\n%s", noise, got)
		}
	}
	if rtkBodyLineCount(got) >= rtkBodyLineCount(uvInstallFixture) {
		t.Fatalf("the filter did not shrink the body: %d lines in, %d lines out",
			rtkBodyLineCount(uvInstallFixture), rtkBodyLineCount(got))
	}
}

func TestUvInstallFilterKeepsResolutionError(t *testing.T) {
	got := rtkToolResult(t, "uv pip install definitely-not-a-real-package-xyz", uvErrorFixture)
	for _, want := range []string{
		"error: No solution found when resolving dependencies",
		"  cause: Because definitely-not-a-real-package-xyz was not found in the package registry and you require definitely-not-a-real-package-xyz, we can conclude that your requirements are unsatisfiable.",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("error payload line was mangled or dropped:\nwant: %q\ngot:\n%s", want, got)
		}
	}
}

// Resolved + Installed are the summary pair of a real uv sync.
func TestUvSyncFilterKeepsSummaryPair(t *testing.T) {
	in := "Resolved 10 packages in 5ms\n" +
		"Prepared 10 packages in 12ms\n"
	for i := range 40 {
		in += " + dependency-package-" + itoa(i) + "==1.0.1\n"
	}
	in += "Installed 10 packages in 20ms\n" +
		" + certifi==2026.11.20\n" +
		" + requests==2.34.2\n"
	got := rtkToolResult(t, "uv sync", in)
	for _, want := range []string{"Resolved 10 packages in 5ms", "Installed 10 packages in 20ms"} {
		if !strings.Contains(got, want) {
			t.Fatalf("summary line was dropped:\nwant: %q\ngot:\n%s", want, got)
		}
	}
	for _, noise := range []string{" + certifi==", " + requests=="} {
		if strings.Contains(got, noise) {
			t.Fatalf("progress noise survived: %q\ngot:\n%s", noise, got)
		}
	}
}

// A uv-unrelated install log under another command is never filtered.
func TestUvInstallFilterNoOpOnUnrelatedContent(t *testing.T) {
	in := "build log:\n" + "step 1 configured\n" + "step 2 compiled\n" + "step 3 linked ok\n" + "step 4 packaged ok\n" + "step 5 deployed ok\n" + "all steps green\n"
	got := rtkToolResult(t, "cat build.log", in)
	if got != in {
		t.Fatalf("unrelated content was rewritten.\ninput:\n%s\noutput:\n%s", in, got)
	}
}
