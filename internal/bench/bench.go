// Package bench drives a fixed-size load profile against one URL and reports
// throughput, latency percentiles and failures.
//
// It is what `9router-go bench` wraps. 9router-rust ships the same one-command
// benchmark (`9router bench --concurrency 50 --requests 1000`), and this
// gateway's performance claims (32k RPS, 42MB RSS) deserve an
// operator-reproducible proof rather than a script in benchmark/. The script
// harness still owns the deeper measurements (SSE TTFT against a real chat
// payload); this package is the one-command number.
package bench

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// Config is one load profile. Concurrency workers draw from a shared request
// budget until it is spent, so total requests is exact rather than per-worker
// rounded.
type Config struct {
	URL         string
	Method      string
	Body        []byte
	Headers     map[string]string
	Concurrency int
	Requests    int
	// Timeout bounds one request, not the whole run.
	Timeout time.Duration
}

// Result is what one run produced. Durations cover completed requests
// (successful or not); a request that never completed counts as failed with no
// latency sample.
type Result struct {
	Total    int
	Success  int
	Failed   int
	Duration time.Duration
	RPS      float64
	Min      time.Duration
	Avg      time.Duration
	P50      time.Duration
	P95      time.Duration
	P99      time.Duration
	Max      time.Duration
	// Statuses counts HTTP status codes seen; a transport error records 0.
	Statuses map[int]int
}

// Run executes the profile and blocks until every request finished.
func Run(ctx context.Context, cfg Config) (Result, error) {
	if cfg.URL == "" {
		return Result{}, fmt.Errorf("bench: target URL is empty")
	}
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 1
	}
	if cfg.Requests <= 0 {
		cfg.Requests = 1
	}
	method := cfg.Method
	if method == "" {
		method = http.MethodGet
	}

	client := &http.Client{
		Timeout: cfg.Timeout,
		// The pool must cover every worker or the load profile measures
		// connection churn instead of the server.
		Transport: &http.Transport{MaxIdleConns: cfg.Concurrency, MaxIdleConnsPerHost: cfg.Concurrency},
	}

	var (
		mu       sync.Mutex
		latences []time.Duration
		statuses = map[int]int{}
		done     int
	)
	work := make(chan struct{}, cfg.Requests)
	for i := 0; i < cfg.Requests; i++ {
		work <- struct{}{}
	}
	close(work)

	start := time.Now()
	var wg sync.WaitGroup
	for w := 0; w < cfg.Concurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range work {
				lat, status, err := one(ctx, client, method, cfg)
				// Only a completed, non-error response enters the percentiles:
				// a 500 reads as failure, and a transport error carries no
				// latency at all.
				if err == nil && status < 400 {
					mu.Lock()
					done++
					statuses[status]++
					latences = append(latences, lat)
					mu.Unlock()
					continue
				}
				mu.Lock()
				done++
				statuses[status]++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	elapsed := time.Since(start)

	sort.Slice(latences, func(i, j int) bool { return latences[i] < latences[j] })
	res := Result{
		Total:    done,
		Failed:   done - len(latences),
		Duration: elapsed,
		Statuses: statuses,
	}
	res.Success = len(latences)
	if elapsed > 0 {
		res.RPS = float64(done) / elapsed.Seconds()
	}
	if len(latences) > 0 {
		res.Min = latences[0]
		res.Max = latences[len(latences)-1]
		var sum time.Duration
		for _, l := range latences {
			sum += l
		}
		res.Avg = sum / time.Duration(len(latences))
		res.P50 = latences[len(latences)*50/100]
		res.P95 = latences[len(latences)*95/100]
		res.P99 = latences[len(latences)*99/100]
	}
	return res, nil
}

// one fires one request and reports its latency, response status (0 on a
// transport error) and whether it completed.
func one(ctx context.Context, client *http.Client, method string, cfg Config) (time.Duration, int, error) {
	var body *strings.Reader
	if cfg.Body != nil {
		body = strings.NewReader(string(cfg.Body))
	}
	var req *http.Request
	var err error
	if body != nil {
		req, err = http.NewRequestWithContext(ctx, method, cfg.URL, body)
	} else {
		req, err = http.NewRequestWithContext(ctx, method, cfg.URL, nil)
	}
	if err != nil {
		return 0, 0, err
	}
	for k, v := range cfg.Headers {
		req.Header.Set(k, v)
	}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return 0, 0, err
	}
	// The close error is a drained-body read from a connection we are already
	// releasing; the repo's accepted form for deferring it is the wrapper.
	defer func() { _ = resp.Body.Close() }()
	// Drain fully so the connection returns to the pool reusable; a partial
	// read leaves the rest of the body unread and forces a close per request,
	// which measures connection churn instead of the server.
	_, _ = io.Copy(io.Discard, resp.Body)
	return time.Since(start), resp.StatusCode, nil
}

// Report renders a result as the ASCII table printed by the CLI.
func Report(r Result) string {
	var b strings.Builder
	fmt.Fprintf(&b, "  requests:   %d total, %d ok, %d failed\n", r.Total, r.Success, r.Failed)
	fmt.Fprintf(&b, "  duration:   %s\n", r.Duration.Round(time.Millisecond))
	fmt.Fprintf(&b, "  throughput: %.1f req/s\n", r.RPS)
	if r.Success > 0 {
		fmt.Fprintf(&b, "  latency:    min %s  avg %s  p50 %s  p95 %s  p99 %s  max %s\n",
			r.Min.Round(time.Microsecond), r.Avg.Round(time.Microsecond),
			r.P50.Round(time.Microsecond), r.P95.Round(time.Microsecond),
			r.P99.Round(time.Microsecond), r.Max.Round(time.Microsecond))
	}
	if len(r.Statuses) > 0 {
		codes := make([]int, 0, len(r.Statuses))
		for code := range r.Statuses {
			codes = append(codes, code)
		}
		sort.Ints(codes)
		parts := make([]string, 0, len(codes))
		for _, code := range codes {
			if code == 0 {
				parts = append(parts, fmt.Sprintf("transport-error:%d", r.Statuses[code]))
				continue
			}
			parts = append(parts, fmt.Sprintf("%d:%d", code, r.Statuses[code]))
		}
		fmt.Fprintf(&b, "  statuses:    %s\n", strings.Join(parts, "  "))
	}
	return b.String()
}
