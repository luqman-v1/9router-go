package tokensaver

import (
	"fmt"
	"regexp"
	"strings"
)

const devserverMinStreamLines = 100

const devserverCollapseRunMin = 50

var (
	// reDevserverRequest matches the access-log shapes next, vite, uvicorn,
	// flask/werkzeug, http.server and artisan print:
	//
	//	GET / 200 45ms
	//	INFO: 127.0.0.1 - "GET /items HTTP/1.1" 200 OK
	//	127.0.0.1 - - [17/Dec/2026 10:00:00] "GET / HTTP/1.1" 200 -
	reDevserverRequest = regexp.MustCompile(`(?i)\b(GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)\s+"?(/[^"\s]*|\S+?)"?(?:\s+HTTP/[\d.]+)?"?[^"\d]*(\d{3})\b`)
	// Rails logs one request as a Started/Completed pair, so the (method,
	// path) and the status arrive on different lines.
	reRailsStarted   = regexp.MustCompile(`^Started (GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS) "([^"]*)"`)
	reRailsCompleted = regexp.MustCompile(`^Completed (\d{3})`)
)

type devserverRequest struct {
	method, path string
}

func devserverRequestOf(line string, rails *devserverRequest) (devserverRequest, string, bool) {
	if m := reRailsStarted.FindStringSubmatch(line); m != nil {
		*rails = devserverRequest{m[1], m[2]}
		return devserverRequest{}, "", false
	}
	if m := reRailsCompleted.FindStringSubmatch(line); m != nil && rails.method != "" {
		req := *rails
		*rails = devserverRequest{}
		return req, m[1], true
	}
	m := reDevserverRequest.FindStringSubmatch(line)
	if m == nil {
		return devserverRequest{}, "", false
	}
	*rails = devserverRequest{}
	return devserverRequest{strings.ToUpper(m[1]), m[2]}, m[3], true
}

func devserverStatusCollapsible(status string) bool {
	return len(status) == 3 && status[0] >= '2' && status[0] <= '3'
}

func collapseDevserverRequests(s string) (string, bool) {
	lines := strings.Split(s, "\n")
	if len(lines) < devserverMinStreamLines {
		return s, false
	}
	seen := make(map[devserverRequest]bool)
	out := make([]string, 0, len(lines))
	var run []string
	changed := false
	var rails devserverRequest
	flush := func() {
		if len(run) > devserverCollapseRunMin {
			out = append(out, fmt.Sprintf("... (%d more requests; last: %s)", len(run), run[len(run)-1]))
			changed = true
		} else {
			out = append(out, run...)
		}
		run = run[:0]
	}
	for _, line := range lines {
		req, status, ok := devserverRequestOf(line, &rails)
		if !ok || !devserverStatusCollapsible(status) {
			// Not a request line, or a 4xx/5xx: kept verbatim, and a failure
			// line never establishes the pair's first healthy response.
			flush()
			out = append(out, line)
			continue
		}
		if !seen[req] {
			seen[req] = true
			flush()
			out = append(out, line)
			continue
		}
		run = append(run, line)
	}
	flush()
	if !changed {
		return s, false
	}
	joined := strings.Join(out, "\n")
	if len(joined) >= len(s) {
		return s, false
	}
	return joined, true
}
