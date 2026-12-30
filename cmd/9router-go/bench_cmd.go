package main

import (
	"fmt"
	"strconv"
	"time"

	"github.com/urfave/cli/v2"

	"9router/proxy/internal/bench"
)

// benchCommand is the `bench` subcommand: a one-command reproducible load
// profile against the running gateway (parity with 9router-rust's
// `9router bench`). The default target is this process's own daemon URL with
// the health path, so a plain `9router-go bench` measures the local gateway
// with no arguments.
func benchCommand() *cli.Command {
	return &cli.Command{
		Name:  "bench",
		Usage: "Load-test a URL (default: the local gateway's /api/health) and print throughput and latency",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "target", Usage: "full URL to bench; overrides the default local gateway URL"},
			&cli.StringFlag{Name: "path", Value: "/api/health", Usage: "path appended to the default target"},
			&cli.StringFlag{Name: "method", Value: "GET", Usage: "HTTP method"},
			&cli.StringFlag{Name: "body", Usage: "request body (implies POST unless --method is set)"},
			&cli.StringFlag{Name: "api-key", Usage: "Authorization: Bearer <key> header"},
			&cli.IntFlag{Name: "concurrency", Aliases: []string{"c"}, Value: 50, Usage: "parallel workers"},
			&cli.IntFlag{Name: "requests", Aliases: []string{"n"}, Value: 1000, Usage: "total requests"},
			&cli.DurationFlag{Name: "timeout", Value: 10 * time.Second, Usage: "per-request timeout"},
		},
		Action: benchRun,
	}
}

func benchRun(cCtx *cli.Context) error {
	target := cCtx.String("target")
	if target == "" {
		target = daemonURL() + cCtx.String("path")
	}

	method := cCtx.String("method")
	var body []byte
	if b := cCtx.String("body"); b != "" {
		body = []byte(b)
		if !cCtx.IsSet("method") {
			method = "POST"
		}
	}
	headers := map[string]string{}
	if key := cCtx.String("api-key"); key != "" {
		headers["Authorization"] = "Bearer " + key
	}

	cfg := bench.Config{
		URL:         target,
		Method:      method,
		Body:        body,
		Headers:     headers,
		Concurrency: cCtx.Int("concurrency"),
		Requests:    cCtx.Int("requests"),
		Timeout:     cCtx.Duration("timeout"),
	}
	if cfg.Concurrency <= 0 || cfg.Requests <= 0 {
		return fmt.Errorf("bench: --concurrency and --requests must be > 0 (got %d and %d)", cfg.Concurrency, cfg.Requests)
	}

	fmt.Printf("bench %s %s  c=%d n=%d\n", cfg.Method, cfg.URL, cfg.Concurrency, cfg.Requests)
	res, err := bench.Run(cCtx.Context, cfg)
	if err != nil {
		return fmt.Errorf("bench: %w", err)
	}
	fmt.Print(bench.Report(res))
	if res.Failed > 0 {
		// Non-zero exit so a scripted bench fails loudly instead of reporting
		// a clean run that mostly errored.
		return fmt.Errorf("bench: %d of %s requests failed", res.Failed, strconv.Itoa(res.Total))
	}
	return nil
}
