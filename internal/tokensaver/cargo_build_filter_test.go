package tokensaver

import (
	"strings"
	"testing"
)

// Real `cargo build` failure output captured on this host (paths sanitized:
// the Compiling line is dropped anyway, and an absolute home path is not the
// payload).
const cargoBuildFailFixture = "   Compiling cargoboom v0.1.0 (/app)\n" +
	"error[E0369]: cannot add `{integer}` to `()`\n" +
	" --> src/main.rs:3:22\n" +
	"  |\n" +
	"3 |     println!(\"{}\", x + 1);\n" +
	"  |                    - ^ - {integer}\n" +
	"  |                    |\n" +
	"  |                    ()\n" +
	"\n" +
	"warning: unused variable: `unused`\n" +
	" --> src/main.rs:6:9\n" +
	"  |\n" +
	"6 |     let unused = 5;\n" +
	"  |         ^^^^^^ help: if this is intentional, prefix it with an underscore: `_unused`\n" +
	"  |\n" +
	"  = note: `#[warn(unused_variables)]` (part of `#[warn(unused)]`) on by default\n" +
	"\n" +
	"For more information about this error, try `rustc --explain E0369`.\n" +
	"warning: `cargoboom` (bin \"cargoboom\") generated 1 warning\n" +
	"error: could not compile `cargoboom` (bin \"cargoboom\") due to 1 previous error; 1 warning emitted"

// Real `rustc` failure output captured on this host (path sanitized).
const rustcFailFixture = "error[E0369]: cannot add `{integer}` to `()`\n" +
	" --> /app/src/main.rs:3:22\n" +
	"  |\n" +
	"3 |     println!(\"{}\", x + 1);\n" +
	"  |                    - ^ - {integer}\n" +
	"  |                    |\n" +
	"  |                    ()\n" +
	"\n" +
	"warning: unused variable: `unused`\n" +
	" --> /app/src/main.rs:6:9\n" +
	"  |\n" +
	"6 |     let unused = 5;\n" +
	"  |         ^^^^^^ help: if this is intentional, prefix it with an underscore: `_unused`\n" +
	"  |\n" +
	"  = note: `#[warn(unused_variables)]` (part of `#[warn(unused)]`) on by default\n" +
	"\n" +
	"error: aborting due to 1 previous error; 1 warning emitted\n" +
	"\n" +
	"For more information about this error, try `rustc --explain E0369`."

func TestCargoBuildFilterKeepsErrorPayload(t *testing.T) {
	got := rtkToolResult(t, "cargo build", cargoBuildFailFixture)

	// The compiler diagnostics and their code spans survive byte-identical.
	for _, want := range []string{
		"error[E0369]: cannot add `{integer}` to `()`",
		" --> src/main.rs:3:22",
		"3 |     println!(\"{}\", x + 1);",
		"  |                    - ^ - {integer}",
		"  |                    ()",
		"warning: unused variable: `unused`",
		" --> src/main.rs:6:9",
		"6 |     let unused = 5;",
		"  |         ^^^^^^ help: if this is intentional, prefix it with an underscore: `_unused`",
		"  = note: `#[warn(unused_variables)]` (part of `#[warn(unused)]`) on by default",
		"For more information about this error, try `rustc --explain E0369`.",
		"warning: `cargoboom` (bin \"cargoboom\") generated 1 warning",
		"error: could not compile `cargoboom` (bin \"cargoboom\") due to 1 previous error; 1 warning emitted",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("diagnostic line was mangled or dropped:\nwant: %q\ngot:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Compiling cargoboom") {
		t.Fatalf("progress noise survived:\n%s", got)
	}
	if rtkBodyLineCount(got) >= rtkBodyLineCount(cargoBuildFailFixture) {
		t.Fatalf("the filter did not shrink the body: %d lines in, %d lines out",
			rtkBodyLineCount(cargoBuildFailFixture), rtkBodyLineCount(got))
	}
}

func TestCargoBuildFilterRustcKeepsErrorPayload(t *testing.T) {
	got := rtkToolResult(t, "rustc /app/src/main.rs", rustcFailFixture)
	for _, want := range []string{
		"error[E0369]: cannot add `{integer}` to `()`",
		" --> /app/src/main.rs:3:22",
		"3 |     println!(\"{}\", x + 1);",
		"error: aborting due to 1 previous error; 1 warning emitted",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("diagnostic line was mangled or dropped:\nwant: %q\ngot:\n%s", want, got)
		}
	}
	if rtkBodyLineCount(got) >= rtkBodyLineCount(rustcFailFixture) {
		t.Fatalf("the filter did not shrink the body: %d lines in, %d lines out",
			rtkBodyLineCount(rustcFailFixture), rtkBodyLineCount(got))
	}
}

// A successful build's payload is the finished profile line, not the progress.
func TestCargoBuildFilterSuccessKeepsFinishedLine(t *testing.T) {
	in := "    Updating crates.io index\n"
	for i := range 12 {
		in += "   Compiling crate" + itoa(i) + " v0.1." + itoa(i) + " (" + itoa(i) + "/12)\n"
	}
	in += "    Finished `dev` profile [unoptimized + debuginfo] target(s) in 0.52s\n"
	got := rtkToolResult(t, "cargo build", in)
	if !strings.Contains(got, "    Finished `dev` profile [unoptimized + debuginfo] target(s) in 0.52s") {
		t.Fatalf("the finished line was dropped:\n%s", got)
	}
	if strings.Contains(got, "Compiling") {
		t.Fatalf("progress noise survived:\n%s", got)
	}
}

// `cargo run` is program output, not build output: never filtered.
func TestCargoBuildFilterNoOpOnCargoRunOutput(t *testing.T) {
	in := "server listening on :8080\n"
	for i := range 12 {
		in += "request " + itoa(i) + " handled in " + itoa(i) + "ms\n"
	}
	got := rtkToolResult(t, "cargo run", in)
	if got != in {
		t.Fatalf("program output was rewritten.\ninput:\n%s\noutput:\n%s", in, got)
	}
}
