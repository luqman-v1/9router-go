package tokensaver

import (
	"fmt"
	"strings"
	"testing"
)

// xxdDump builds an xxd-style dump: `head` distinct rows, `zero` rows of one
// zero-fill run, `tail` distinct rows. Offsets step by 0x10 from 0x00000000.
// No trailing newline, so trimmed == text.
func xxdDump(head, zero, tail int) string {
	var b strings.Builder
	row := func(off int, firstWord string) {
		words := strings.Fields(firstWord)
		for len(words) < 8 {
			words = append(words, "0000")
		}
		fmt.Fprintf(&b, "%08x: %s  %s\n", off, strings.Join(words, " "), strings.Repeat(".", 16))
	}
	off := 0
	for i := 0; i < head; i++ {
		row(off, fmt.Sprintf("00ff 01%02x", i))
		off += 0x10
	}
	for i := 0; i < zero; i++ {
		row(off, "0000")
		off += 0x10
	}
	for i := 0; i < tail; i++ {
		row(off, fmt.Sprintf("0%xfe 02%02x", i%10, i))
		off += 0x10
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// odDump builds an od-style dump (`od -A x -t x1`): bare hex offset, no
// colon, space-separated byte columns.
func odDump(zero int) string {
	var b strings.Builder
	b.WriteString("000000 1f 8b 08 00 00 00 00 00 00 03 ed 5d 7d 6c 1c 55\n")
	b.WriteString("000010 d6 be c7 f1 9d 7b 9e 29 ee 14 25 a3 50 08 0a c3\n")
	off := 0x20
	for i := 0; i < zero; i++ {
		fmt.Fprintf(&b, "%06x 00 00 00 00 00 00 00 00 00 00 00 00 00 00 00 00\n", off)
		off += 0x10
	}
	fmt.Fprintf(&b, "%06x d3 4b 0f 51 9a 4a c6 2f 8a 7f 61 5c 30 8b 9c 0f\n", off)
	return b.String()
}

func TestHexdumpFilterCollapsesZeroFillRuns(t *testing.T) {
	in := xxdDump(4, 400, 4)
	got := CompressTextWithCommand(in, "xxd payload.bin", DefaultRTKConfig())

	for _, want := range []string{
		"00000000: 00ff 0100 0000 0000 0000 0000 0000 0000  ................",
		// The first row of the zero-fill run is kept.
		"00000040: 0000 0000 0000 0000 0000 0000 0000 0000  ................",
		// The range marker names the run's first and last offsets.
		"... (rows 0x40-0x1930 identical to previous)",
		// The dump's last 4 lines are kept verbatim.
		"00001970: 03fe 0203 0000 0000 0000 0000 0000 0000  ................",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("kept-verbatim line missing from output:\nwant: %q\ngot:\n%s", want, got)
		}
	}
	if strings.Contains(got, "00000800:") {
		t.Fatalf("a middle zero-fill row survived the collapse:\n%s", got)
	}
	if rtkBodyLineCount(got) >= rtkBodyLineCount(in) {
		t.Fatalf("the filter did not shrink the dump: %d lines in, %d lines out",
			rtkBodyLineCount(in), rtkBodyLineCount(got))
	}
}

// od-style rows (different column layout, no colon) are recognised too.
func TestHexdumpFilterCollapsesOdStyleRows(t *testing.T) {
	in := odDump(16)
	got := CompressTextWithCommand(in, "od -A x -t x1 core", DefaultRTKConfig())
	if !strings.Contains(got, "... (rows 0x40-0xe0 identical to previous)") {
		t.Fatalf("the od zero run was not collapsed:\ngot:\n%s", got)
	}
	if strings.Contains(got, "000070 00 00 00 00") {
		t.Fatalf("a middle zero row survived the collapse:\n%s", got)
	}
	if !strings.Contains(got, "000000 1f 8b 08 00 00 00 00 00 00 03 ed 5d 7d 6c 1c 55") {
		t.Fatalf("the head of the dump was lost:\n%s", got)
	}
	if rtkBodyLineCount(got) >= rtkBodyLineCount(in) {
		t.Fatalf("the filter did not shrink the dump: %d lines in, %d lines out",
			rtkBodyLineCount(in), rtkBodyLineCount(got))
	}
}

// Min-save: a dump with no run of >= 10 identical payload rows passes through
// byte-identical.
func TestHexdumpFilterLeavesShortDumpUntouched(t *testing.T) {
	in := xxdDump(8, 4, 4)
	got := CompressTextWithCommand(in, "xxd payload.bin", DefaultRTKConfig())
	if got != in {
		t.Fatalf("a dump without a collapsible run was rewritten:\ninput:\n%s\noutput:\n%s", in, got)
	}
}

// Command-known lane only: the same dump under an unknown command is a Read
// of a saved file and must stay intact.
func TestHexdumpFilterNoOpWithoutHexdumpCommand(t *testing.T) {
	in := xxdDump(4, 400, 4)
	got := CompressTextWithCommand(in, "", DefaultRTKConfig())
	if got != in {
		t.Fatalf("content-lane dump was rewritten:\ninput:\n%s\noutput:\n%s", in, got)
	}
}
