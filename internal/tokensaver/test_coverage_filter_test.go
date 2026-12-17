package tokensaver

import (
	"fmt"
	"strings"
	"testing"
)

// ----- fixtures -----

// pytestCovFixture builds a pytest --cov report: the banner, the column
// header, `covered` rows at 100%, `under` rows below the 90% threshold, and
// the TOTAL row. No trailing newline, so trimmed == text.
func pytestCovFixture(covered, under int) string {
	var b strings.Builder
	b.WriteString("========== test session starts ==========\n")
	b.WriteString("collected 500 items\n\n")
	b.WriteString("src/test_app.py ..........................................          [100%]\n")
	b.WriteString("\n======================== 500 passed in 2.11s ========================\n")
	b.WriteString("\n---------- coverage: platform linux, python 3.12 ----------\n")
	b.WriteString("Name                          Stmts   Miss  Cover   Missing\n")
	b.WriteString("-----------------------------------------------------------\n")
	for i := 0; i < covered; i++ {
		fmt.Fprintf(&b, "src/pkg/mod_%03d.py               42      0   100%%\n", i)
	}
	for i := 0; i < under; i++ {
		fmt.Fprintf(&b, "src/pkg/weak_%03d.py              40     12    70%%   8-14, 33-40\n", i)
	}
	b.WriteString("TOTAL                         9123    211    98%")
	return b.String()
}

// jestCovFixture builds an istanbul text report (jest --coverage / vitest
// --coverage shape): the File header, All files summary, file rows. Istanbul
// prints percentages as bare numbers, without the % sign.
func jestCovFixture(covered, under int) string {
	var b strings.Builder
	b.WriteString("PASS  src/app.test.ts\n")
	b.WriteString("Tests: 12 passed, 12 total\n\n")
	b.WriteString("File                  | % Stmts | % Branch | % Funcs | % Lines | Uncovered Line #s \n")
	b.WriteString("----------------------|---------|----------|---------|----------|------------------\n")
	b.WriteString("All files             |   96.55 |    88.89 |   92.31 |    96.55 |                  \n")
	for i := 0; i < covered; i++ {
		fmt.Fprintf(&b, " src/svc/handler_%03d.ts|     100 |      100 |     100 |      100 |                  \n", i)
	}
	for i := 0; i < under; i++ {
		fmt.Fprintf(&b, " src/svc/weak_%03d.ts   |   75.00 |    66.67 |      80 |    75.00 | 12,44-51         \n", i)
	}
	b.WriteString("----------------------|---------|----------|---------|----------|------------------")
	return b.String()
}

// ----- pytest --cov: covered rows collapse, header/under-threshold/TOTAL stay -----

func TestCoverageFilterCollapsesCoveredPytestRows(t *testing.T) {
	in := pytestCovFixture(34, 3)
	got := CompressTextWithCommand(in, "pytest --cov=src", DefaultRTKConfig())

	for _, want := range []string{
		"---------- coverage: platform linux, python 3.12 ----------",
		"Name                          Stmts   Miss  Cover   Missing",
		"src/pkg/weak_000.py              40     12    70%   8-14, 33-40",
		"src/pkg/weak_002.py              40     12    70%   8-14, 33-40",
		"TOTAL                         9123    211    98%",
		"... (34 files ≥ 90% elided)",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("kept-verbatim line missing from output:\nwant: %q\ngot:\n%s", want, got)
		}
	}
	if strings.Contains(got, "src/pkg/mod_003.py") {
		t.Fatalf("a covered row survived the collapse:\n%s", got)
	}
	if rtkBodyLineCount(got) >= rtkBodyLineCount(in) {
		t.Fatalf("the filter did not shrink the table: %d lines in, %d lines out",
			rtkBodyLineCount(in), rtkBodyLineCount(got))
	}
}

// ----- jest --coverage: istanbul rows carry bare numbers, still recognised -----

func TestCoverageFilterCollapsesCoveredJestRows(t *testing.T) {
	in := jestCovFixture(32, 2)
	got := CompressTextWithCommand(in, "jest --coverage", DefaultRTKConfig())

	for _, want := range []string{
		"File                  | % Stmts | % Branch | % Funcs | % Lines | Uncovered Line #s",
		"All files             |   96.55 |    88.89 |   92.31 |    96.55 |",
		"src/svc/weak_000.ts   |   75.00 |    66.67 |      80 |    75.00 | 12,44-51",
		"... (32 files ≥ 90% elided)",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("kept-verbatim line missing from output:\nwant: %q\ngot:\n%s", want, got)
		}
	}
	if strings.Contains(got, "handler_003.ts") {
		t.Fatalf("a covered row survived the collapse:\n%s", got)
	}
	if rtkBodyLineCount(got) >= rtkBodyLineCount(in) {
		t.Fatalf("the filter did not shrink the table: %d lines in, %d lines out",
			rtkBodyLineCount(in), rtkBodyLineCount(got))
	}
}

// ----- go test -cover: the per-package one-liners are kept verbatim -----

func TestCoverageFilterKeepsGoCoverOneLiners(t *testing.T) {
	in := "ok  \texample.com/api\t0.5s\tcoverage: 83.3% of statements\n" +
		"ok  \texample.com/web\t0.2s\tcoverage: 95.0% of statements\n" +
		"ok  \texample.com/cli\t0.1s\tcoverage: 71.4% of statements"
	got := CompressTextWithCommand(in, "go test -cover ./...", DefaultRTKConfig())
	if got != in {
		t.Fatalf("go cover one-liners were rewritten:\ninput:\n%s\noutput:\n%s", in, got)
	}
}

// ----- min-save: a table under 30 file rows passes through untouched -----

func TestCoverageFilterLeavesShortTablesUntouched(t *testing.T) {
	in := pytestCovFixture(14, 2)
	got := CompressTextWithCommand(in, "pytest --cov=src", DefaultRTKConfig())
	if got != in {
		t.Fatalf("a 16-row table was rewritten:\ninput:\n%s\noutput:\n%s", in, got)
	}
}

// ----- command-known lane only: the same table under an unknown command is
// a Read of a saved report and must stay intact. The fixture is the bare
// table: a full pytest run carries the session banner, which the existing
// test-pytest content patterns claim on every lane. -----

func TestCoverageFilterNoOpWithoutCoverageCommand(t *testing.T) {
	in := "Name                          Stmts   Miss  Cover   Missing\n" +
		"-----------------------------------------------------------\n" +
		"src/pkg/mod_000.py               42      0   100%\n" +
		"src/pkg/mod_001.py               42      0   100%\n" +
		"src/pkg/mod_002.py               42      0   100%\n" +
		"src/pkg/weak_000.py              40     12    70%   8-14, 33-40\n" +
		"TOTAL                            82     12    85%"
	got := CompressTextWithCommand(in, "", DefaultRTKConfig())
	if got != in {
		t.Fatalf("content-lane coverage report was rewritten:\ninput:\n%s\noutput:\n%s", in, got)
	}
}

// ----- a failing run's failure section still wins: it is kept verbatim,
// coverage rows included, and the failure payload is never touched -----

func TestCoverageFilterKeepsFailingRunFailureSection(t *testing.T) {
	in := "========== test session starts ==========\n" +
		"src/test_pay.py F                                        [100%]\n" +
		"================================== FAILURES ==================================\n" +
		"_________________________________ test_charge ________________________________\n" +
		"E   AssertionError: charge amount mismatch: want 1200 got 1100\n" +
		"========================= 1 failed, 9 passed in 0.61s ========================\n" +
		"---------- coverage: platform linux, python 3.12 ----------\n" +
		"Name                          Stmts   Miss  Cover   Missing\n" +
		"-----------------------------------------------------------\n" +
		"src/pkg/mod_000.py               42      0   100%\n" +
		"src/pkg/weak_000.py              40     12    70%   8-14, 33-40\n" +
		"TOTAL                            82     12    85%"
	got := CompressTextWithCommand(in, "pytest --cov=src", DefaultRTKConfig())
	for _, want := range []string{
		"================================== FAILURES ==================================",
		"E   AssertionError: charge amount mismatch: want 1200 got 1100",
		"src/pkg/weak_000.py              40     12    70%   8-14, 33-40",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("failure-section line was mangled or dropped:\nwant: %q\ngot:\n%s", want, got)
		}
	}
}
