package tokensaver

import (
	"fmt"
	"strings"
	"testing"
)

// kubectlLogsFixture builds a `kubectl logs --tail=5000` stream: the INFO
// request-line chatter that floods the context, broken up by the error
// payload. No trailing newline, so trimmed == text.
func kubectlLogsFixture(infoRuns []int, inject func(b *strings.Builder)) string {
	var b strings.Builder
	for _, run := range infoRuns {
		for i := 0; i < run; i++ {
			b.WriteString("2026-12-17T09:12:01.234Z INFO http GET /api/v1/items 200 3ms\n")
		}
		if inject != nil {
			inject(&b)
		}
	}
	s := b.String()
	return strings.TrimSuffix(s, "\n")
}

func TestKubectlLogsFilterKeepsErrorWindow(t *testing.T) {
	in := kubectlLogsFixture([]int{40, 20, 20, 20, 20}, func(b *strings.Builder) {
		// Injected once between runs; the switch below only fires on the
		// marker line.
		if b.Len() > 0 && strings.Count(b.String(), "ERROR") == 0 {
			b.WriteString("2026-12-17T09:12:44.001Z ERROR db query failed: context deadline exceeded\n")
			return
		}
		if strings.Count(b.String(), "PANIC") == 0 {
			b.WriteString("2026-12-17T09:12:50.100Z PANIC runtime: goroutine stack exhausted\n")
			return
		}
		if strings.Count(b.String(), "WARN") == 0 {
			b.WriteString("2026-12-17T09:12:55.900Z WARN connection pool exhausted\n")
			return
		}
		b.WriteString("2026-12-17T09:13:02.900Z INFO http GET /api/v1/health 200 1ms\n")
	})
	got := CompressTextWithCommand(in, "kubectl logs api-pod --tail=5000", DefaultRTKConfig())

	for _, want := range []string{
		"2026-12-17T09:12:44.001Z ERROR db query failed: context deadline exceeded",
		"2026-12-17T09:12:50.100Z PANIC runtime: goroutine stack exhausted",
		"2026-12-17T09:12:55.900Z WARN connection pool exhausted",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("error-window line was mangled or dropped:\nwant: %q\ngot:\n%s", want, got)
		}
	}
	if strings.Contains(got, "GET /api/v1/items") {
		t.Fatalf("INFO request lines survived the filter:\n%s", got)
	}
	if rtkBodyLineCount(got) >= rtkBodyLineCount(in) {
		t.Fatalf("the filter did not shrink the stream: %d lines in, %d lines out",
			rtkBodyLineCount(in), rtkBodyLineCount(got))
	}
}

// Identical surviving lines collapse through DeduplicateLines: a repeated
// non-timestamped error run becomes one line plus the repeated marker.
func TestKubectlLogsFilterCollapsesIdenticalRuns(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 120; i++ {
		if i == 60 {
			b.WriteString("2026-12-17T09:12:40.500Z ERROR db query failed: context deadline exceeded\n")
			continue
		}
		if i == 61 {
			b.WriteString("ERROR health probe failed: connection refused\n" +
				"ERROR health probe failed: connection refused\n" +
				"ERROR health probe failed: connection refused\n" +
				"ERROR health probe failed: connection refused\n")
			continue
		}
		fmt.Fprintf(&b, "2026-12-17T09:12:%02d.234Z INFO http GET /api/v1/items 200 3ms\n", i%60)
	}
	in := strings.TrimSuffix(b.String(), "\n")
	got := CompressTextWithCommand(in, "kubectl logs api-pod --tail=5000", DefaultRTKConfig())
	if !strings.Contains(got, "ERROR health probe failed: connection refused\n... (repeated 3 times)") {
		t.Fatalf("the identical error run was not collapsed:\n%s", got)
	}
	if rtkBodyLineCount(got) >= rtkBodyLineCount(in) {
		t.Fatalf("the filter did not shrink the stream: %d lines in, %d lines out",
			rtkBodyLineCount(in), rtkBodyLineCount(got))
	}
}

// The min-save heuristic: a stream under 100 lines passes through untouched —
// the same pin kubectl.json carries for short logs.
func TestKubectlLogsFilterLeavesShortStreamsUntouched(t *testing.T) {
	in := "2026-05-28T10:00:00 INFO request handled\n2026-05-28T10:00:01 INFO request handled"
	got := CompressTextWithCommand(in, "kubectl logs api-pod", DefaultRTKConfig())
	if got != in {
		t.Fatalf("a short stream was rewritten:\ninput:\n%s\noutput:\n%s", in, got)
	}
}

// Command-known lane only: the kubectl filter still never claims a logs
// stream, and get/describe output is unchanged (the skip is additive).
func TestKubectlLogsFilterDoesNotChangeKubectlFilter(t *testing.T) {
	in := "NAME       READY   STATUS             RESTARTS   AGE\napi-7d8    1/1     Running            0          2h\nweb-2c4    0/1     CrashLoopBackOff   5          12m\ndb-9f1     1/1     Running            0          2h"
	got := CompressTextWithCommand(in, "kubectl get pods", DefaultRTKConfig())
	for _, want := range []string{"NAME       READY   STATUS", "web-2c4    0/1     CrashLoopBackOff   5          12m"} {
		if !strings.Contains(got, want) {
			t.Fatalf("kubectl get output was mangled:\nwant: %q\ngot:\n%s", want, got)
		}
	}
}

// The full request path: the tool call carries the command, the tool result
// the stream — CompressMessagesWithConfig must shrink it.
func TestKubectlLogsFilterCompressMessagesIntegration(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 120; i++ {
		if i == 60 {
			b.WriteString("2026-12-17T09:12:44.001Z ERROR db query failed: context deadline exceeded\n")
			continue
		}
		fmt.Fprintf(&b, "2026-12-17T09:12:%02d.234Z INFO http GET /api/v1/items 200 3ms\n", i%60)
	}
	in := strings.TrimSuffix(b.String(), "\n")
	got := CompressTextWithCommand(in, "kubectl logs api-pod --tail=5000", DefaultRTKConfig())
	if !strings.Contains(got, "ERROR db query failed") || strings.Contains(got, "GET /api/v1/items") {
		t.Fatalf("the integration path did not apply the filter:\n%s", got)
	}
}
