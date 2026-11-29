package main

import (
	"flag"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/urfave/cli/v2"
)

// benchContext builds a CLI context carrying the flags benchRun reads.
func benchContext(t *testing.T, args ...string) *cli.Context {
	t.Helper()
	set := flag.NewFlagSet("bench", flag.ContinueOnError)
	for _, f := range benchCommand().Flags {
		f.Apply(set)
	}
	for _, a := range args {
		parts := strings.SplitN(a, "=", 2)
		if len(parts) != 2 {
			t.Fatalf("flag %q must be name=value", a)
		}
		if err := set.Set(parts[0], parts[1]); err != nil {
			t.Fatalf("set %q: %v", a, err)
		}
	}
	return cli.NewContext(&cli.App{}, set, nil)
}

func TestBenchRunAgainstLocalServer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	ctx := benchContext(t,
		"target="+srv.URL,
		"concurrency=2",
		"requests=6",
		"timeout=2s",
	)
	if err := benchRun(ctx); err != nil {
		t.Fatalf("benchRun: %v", err)
	}
}

func TestBenchRunFailureIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	defer srv.Close()

	ctx := benchContext(t, "target="+srv.URL, "concurrency=1", "requests=2", "timeout=2s")
	err := benchRun(ctx)
	if err == nil || !strings.Contains(err.Error(), "failed") {
		t.Fatalf("expected a failure error, got %v", err)
	}
}

func TestBenchRunRejectsZeroWorkers(t *testing.T) {
	err := benchRun(benchContext(t, "target=http://127.0.0.1:1/x", "concurrency=0", "requests=0"))
	if err == nil || !strings.Contains(err.Error(), "must be > 0") {
		t.Fatalf("expected a guard error, got %v", err)
	}
}

func TestBenchCommandExposesFlags(t *testing.T) {
	cmd := benchCommand()
	names := map[string]bool{}
	for _, f := range cmd.Flags {
		names[f.Names()[0]] = true
	}
	for _, want := range []string{"target", "concurrency", "requests", "api-key", "timeout", "path", "method", "body"} {
		if !names[want] {
			t.Fatalf("bench command missing flag %q", want)
		}
	}
}
