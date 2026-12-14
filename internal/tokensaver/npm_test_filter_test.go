package tokensaver

import (
	"strings"
	"testing"
)

// Real `pnpm test` (jest runner) output captured on the dev host. The jest
// family claims npm/jest invocations by command; without `pnpm test` in its
// command list the output fell through to the generic test path and the
// failure block was not compacted.
const npmTestPnpmFixture = `$ jest
FAIL __tests__/sum.test.js
  ● adds failing numbers

    expect(received).toBe(expected) // Object.is equality

    Expected: 5
    Received: 4

      1 | const sum = (a, b) => a + b;
      2 | test('adds numbers', () => { expect(sum(1, 2)).toBe(3); });
    > 3 | test('adds failing numbers', () => { expect(sum(2, 2)).toBe(5); });
        |                                                        ^
      4 | test('adds strings', () => { expect(sum('a', 'b')).toBe('ab'); });
      5 |

      at Object.toBe (__tests__/sum.test.js:3:56)

Test Suites: 1 failed, 1 total
Tests:       1 failed, 2 passed, 3 total
Snapshots:   0 total
Time:        3.811 s
Ran all test suites.
[ELIFECYCLE] Test failed. See above for more details.
`

func TestNpmTestFilterPnpmTestKeepsFailurePayload(t *testing.T) {
	got := rtkToolResult(t, "pnpm test", npmTestPnpmFixture)

	// The failing suite and its payload lines survive byte-identical.
	for _, want := range []string{
		"FAIL __tests__/sum.test.js",
		"  ● adds failing numbers",
		"    Expected: 5",
		"    Received: 4",
		"Test Suites: 1 failed, 1 total",
		"Tests:       1 failed, 2 passed, 3 total",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("failure payload line was mangled:\nwant: %q\ngot:\n%s", want, got)
		}
	}
	for _, noise := range []string{"$ jest", "Ran all test suites.", "1 | const sum"} {
		if strings.Contains(got, noise) {
			t.Fatalf("noise line survived the filter: %q\ngot:\n%s", noise, got)
		}
	}
	if rtkBodyLineCount(got) >= rtkBodyLineCount(npmTestPnpmFixture) {
		t.Fatalf("the filter did not shrink the body: %d lines in, %d lines out",
			rtkBodyLineCount(npmTestPnpmFixture), rtkBodyLineCount(got))
	}
}

// The same output under `pnpm run test` is the same family.
func TestNpmTestFilterPnpmRunTestKeepsFailurePayload(t *testing.T) {
	got := rtkToolResult(t, "pnpm run test", npmTestPnpmFixture)
	for _, want := range []string{"FAIL __tests__/sum.test.js", "Test Suites: 1 failed, 1 total"} {
		if !strings.Contains(got, want) {
			t.Fatalf("failure payload line was mangled under `pnpm run test`:\nwant: %q\ngot:\n%s", want, got)
		}
	}
	if rtkBodyLineCount(got) >= rtkBodyLineCount(npmTestPnpmFixture) {
		t.Fatalf("the filter did not shrink the body: %d lines in, %d lines out",
			rtkBodyLineCount(npmTestPnpmFixture), rtkBodyLineCount(got))
	}
}

// A body that merely mentions jest output under another command is not that
// command's output: a filter must never apply to unrelated content.
func TestNpmTestFilterNoOpOnUnrelatedContent(t *testing.T) {
	input := "deploy checklist:\n1. build the image\n2. push the tag\n3. verify health\n"
	got := rtkToolResult(t, "cat src/notes.txt", input)
	if got != input {
		t.Fatalf("unrelated content was rewritten.\ninput:\n%s\noutput:\n%s", input, got)
	}
}
