package tokensaver

import (
	"fmt"
	"strings"
	"testing"
)

// A next-dev run: startup banner, first request per (method, path), a 500,
// an error with its stack, and a hot-reload flood of 2xx repeats whose lines
// differ (so the line-dedup stage cannot claim them first).
func nextDevFixture() string {
	var b strings.Builder
	b.WriteString("> next dev --port 3000\n")
	b.WriteString("  ▲ Next.js 15.1.0\n")
	b.WriteString("  - Local:  http://localhost:3000\n")
	b.WriteString("  ✓ Ready in 1.2s\n")
	b.WriteString(" ✓ Compiled / in 214ms\n")
	b.WriteString("GET / 200 45ms\n")
	b.WriteString("GET /_next/static/css/app.css 200 3ms\n")
	b.WriteString("GET /api/items 200 12ms\n")
	b.WriteString("GET /api/broken 500 22ms\n")
	for i := 0; i < 400; i++ {
		switch i % 3 {
		case 0:
			b.WriteString("GET / 200 9ms\n")
		case 1:
			b.WriteString("GET /_next/static/css/app.css 200 4ms\n")
		default:
			fmt.Fprintf(&b, "GET /api/items 200 %dms\n", 7+i%13)
		}
	}
	b.WriteString(" ⨯ Error: Object not found\n")
	b.WriteString("    at handler (app/api/items/route.ts:12:5)\n")
	return b.String()
}

func TestDevserverRequestsCollapsesNextDevFlood(t *testing.T) {
	in := nextDevFixture()
	got, changed := collapseDevserverRequests(in)
	if !changed {
		t.Fatal("the request flood was not collapsed")
	}
	for _, want := range []string{
		"▲ Next.js 15.1.0",
		"  ✓ Ready in 1.2s",
		"GET / 200 45ms",
		"GET /_next/static/css/app.css 200 3ms",
		"GET /api/items 200 12ms",
		"GET /api/broken 500 22ms",
		" ⨯ Error: Object not found",
		"    at handler (app/api/items/route.ts:12:5)",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("a kept line was dropped: %q\n%s", want, truncateForMessage(got))
		}
	}
	if !strings.Contains(got, "... (400 more requests; last: GET / 200 9ms)") {
		t.Fatalf("the flood marker is missing:\n%s", truncateForMessage(got))
	}
	if strings.Count(got, "GET /api/items 200") != 1 {
		t.Fatalf("repeat request lines survived: %d", strings.Count(got, "GET /api/items 200"))
	}
}

// uvicorn's access log: the banner and the error stay, the 2xx flood collapses.
func TestDevserverRequestsCollapsesUvicornFlood(t *testing.T) {
	var b strings.Builder
	b.WriteString("INFO:     Started server process [4242]\n")
	b.WriteString("INFO:     Uvicorn running on http://127.0.0.1:8000 (Press CTRL+C to quit)\n")
	b.WriteString("INFO:     127.0.0.1 - \"GET /items HTTP/1.1\" 500 Internal Server Error\n")
	for i := 0; i < 300; i++ {
		b.WriteString("INFO:     127.0.0.1 - \"GET /items HTTP/1.1\" 200 OK\n")
	}
	b.WriteString("INFO:     127.0.0.1 - \"POST /items HTTP/1.1\" 422 Unprocessable Entity\n")
	in := b.String()
	got, changed := collapseDevserverRequests(in)
	if !changed {
		t.Fatal("the request flood was not collapsed")
	}
	if !strings.Contains(got, "Uvicorn running on http://127.0.0.1:8000") {
		t.Fatal("the startup banner was dropped")
	}
	if !strings.Contains(got, "500 Internal Server Error") || !strings.Contains(got, "422 Unprocessable Entity") {
		t.Fatalf("a 4xx/5xx line was dropped:\n%s", truncateForMessage(got))
	}
	if !strings.Contains(got, "... (299 more requests; last: INFO:     127.0.0.1 - \"GET /items HTTP/1.1\" 200 OK)") {
		t.Fatalf("the flood marker is missing:\n%s", truncateForMessage(got))
	}
}

// Streams under 100 lines pass through untouched, and so does a body with no
// request lines at all.
func TestDevserverRequestsMinSave(t *testing.T) {
	small := strings.Repeat("GET / 200 5ms\n", 90)
	if got, changed := collapseDevserverRequests(small); changed || got != small {
		t.Fatal("a 90-line stream was rewritten although the floor is 100")
	}
	quiet := strings.Repeat("plain log line\n", 150)
	if got, changed := collapseDevserverRequests(quiet); changed || got != quiet {
		t.Fatal("a body without request lines was rewritten")
	}
}

// Repeated 4xx/5xx lines are signal: they survive verbatim even past the
// run threshold.
func TestDevserverRequestsKeepsRepeatedFailures(t *testing.T) {
	in := "▲ Next.js 15.1.0\n" + strings.Repeat("POST /api/pay 500 12ms\n", 100) + "done\n"
	got, changed := collapseDevserverRequests(in)
	if changed || got != in {
		t.Fatal("repeated 5xx lines were collapsed")
	}
}

// The command-known lane: npm run dev and uvicorn both collapse, and
// `vite build` still routes to build-vite.
func TestDevserverRequestsCommandLane(t *testing.T) {
	cfg := DefaultRTKConfig()
	got := CompressTextWithCommand(nextDevFixture(), "npm run dev", cfg)
	if !strings.Contains(got, "... (400 more requests; last: GET / 200 9ms)") {
		t.Fatalf("the flood marker is missing on the npm run dev lane:\n%s", truncateForMessage(got))
	}
	m := MatchFilter("GET / 200 3ms\n"+strings.Repeat("GET /api/x 200 3ms\n", 300), "vite build", cfg)
	if m == nil || m.ID != "build-vite" {
		t.Fatalf("vite build routed to %v, want build-vite", m)
	}
	for _, command := range []string{"next dev", "vite", "flask run", "rails s", "php artisan serve", "python -m http.server", "npm start"} {
		if m := MatchFilter(strings.Repeat("GET / 200 3ms\n", 150), command, cfg); m == nil || m.ID != "devserver-requests" {
			t.Fatalf("%q routed to %v, want devserver-requests", command, m)
		}
	}
}

// The per-filter toggle routes the command away from the collapse.
func TestDevserverRequestsToggleOff(t *testing.T) {
	cfg := DefaultRTKConfig()
	cfg.Filters = map[string]bool{"devserver-requests": false}
	if m := MatchFilter(strings.Repeat("GET / 200 3ms\n", 150), "npm run dev", cfg); m != nil && m.ID == "devserver-requests" {
		t.Fatal("rtkFilters[devserver-requests]=false did not disable the filter")
	}
}
