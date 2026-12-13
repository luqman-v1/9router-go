package audit

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// scopeName is the instrumentation scope of exported audit records.
const scopeName = "9router/proxy/internal/audit"

// EventNamePrefix prefixes every exported event.name. The keirouter.audit.*
// namespaces are kept deliberately: the audit-log wire contract (column names,
// OTel attribute namespaces) is aligned with upstream so a SIEM importer that
// already knows the KeiRouter shape ingests this gateway's rows unchanged.
const EventNamePrefix = "keirouter.audit."

// defaultServiceName is the service.name resource attribute when neither the
// OTEL_SERVICE_NAME variable nor a caller-supplied name sets it.
const defaultServiceName = "9router-go"

// OTLPConfig configures an OTLPExporter. Build it with ResolveOTLPConfig.
type OTLPConfig struct {
	// URL is the full logs endpoint, e.g. http://collector:4318/v1/logs.
	URL           string
	Headers       map[string]string
	Gzip          bool
	Timeout       time.Duration
	BatchSize     int
	FlushInterval time.Duration
	MaxRetries    int
	QueueSize     int
	// Resource holds the resource attributes (service.name, ...).
	Resource map[string]string
	// Scope is the instrumentation scope name. Empty means the audit scope.
	Scope string
	// ScopeVersion is reported as the instrumentation scope version.
	ScopeVersion string
	// Client is the HTTP client used to post batches. Empty means a fresh
	// client bounded by Timeout.
	Client *http.Client
	// Logger receives export warnings. Empty means slog.Default().
	Logger *slog.Logger
}

// ResolveOTLPConfig builds an OTLPConfig from the standard OTel environment
// variables. ok is false when no logs endpoint is configured (export off);
// err explains a configuration that cannot work (e.g. a gRPC-only protocol).
// The getenv hook is injected so tests exercise env resolution deterministically.
func ResolveOTLPConfig(version, instanceID string, getenv func(string) string) (cfg OTLPConfig, ok bool, err error) {
	endpoint := getenv("OTEL_EXPORTER_OTLP_LOGS_ENDPOINT")
	if endpoint == "" {
		// The generic endpoint takes the /v1/logs path; the signal-specific
		// one is used verbatim, per the OTel spec.
		if base := getenv("OTEL_EXPORTER_OTLP_ENDPOINT"); base != "" {
			endpoint = logsURL(base)
		}
	}
	if endpoint == "" {
		return cfg, false, nil
	}
	if getenv("OTEL_EXPORTER_OTLP_LOGS_PROTOCOL") == "grpc" ||
		(getenv("OTEL_EXPORTER_OTLP_LOGS_PROTOCOL") == "" && getenv("OTEL_EXPORTER_OTLP_PROTOCOL") == "grpc") {
		return cfg, false, errors.New("audit: OTLP export supports http/json and http/protobuf endpoints only; " +
			"OTEL_EXPORTER_OTLP_PROTOCOL=grpc is set — set OTEL_EXPORTER_OTLP_LOGS_ENDPOINT to the collector's HTTP port (4318)")
	}
	u, perr := url.Parse(endpoint)
	if perr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return cfg, false, fmt.Errorf("audit: invalid OTLP endpoint %q", endpoint)
	}
	headers := parseKV(getenv("OTEL_EXPORTER_OTLP_HEADERS"))
	for k, v := range parseKV(getenv("OTEL_EXPORTER_OTLP_LOGS_HEADERS")) {
		headers[k] = v
	}
	resource := parseKV(getenv("OTEL_RESOURCE_ATTRIBUTES"))
	switch {
	case getenv("OTEL_SERVICE_NAME") != "":
		resource["service.name"] = getenv("OTEL_SERVICE_NAME")
	case resource["service.name"] == "":
		resource["service.name"] = defaultServiceName
	}
	if version != "" && resource["service.version"] == "" {
		resource["service.version"] = version
	}
	if instanceID != "" && resource["service.instance.id"] == "" {
		resource["service.instance.id"] = instanceID
	}
	return OTLPConfig{
		URL:           endpoint,
		Headers:       headers,
		Gzip:          true,
		Timeout:       10 * time.Second,
		BatchSize:     256,
		FlushInterval: 2 * time.Second,
		MaxRetries:    3,
		QueueSize:     8192,
		Resource:      resource,
		Scope:         scopeName,
		ScopeVersion:  version,
	}, true, nil
}

// logsURL appends the OTLP logs path to a collector base URL.
func logsURL(base string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if strings.HasSuffix(base, "/v1/logs") {
		return base
	}
	return base + "/v1/logs"
}

// parseKV parses the OTel "k1=v1,k2=v2" list format (values URL-encoded).
func parseKV(s string) map[string]string {
	out := map[string]string{}
	for _, pair := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(pair, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if dec, err := url.QueryUnescape(strings.TrimSpace(v)); err == nil {
			v = dec
		}
		out[k] = strings.TrimSpace(v)
	}
	return out
}

// ExporterStats reports exporter counters.
type ExporterStats struct {
	Endpoint string `json:"endpoint"`
	Queued   int    `json:"queued"`
	Exported int64  `json:"exported"`
	// Failed counts records dropped after the retries ran out.
	Failed int64 `json:"failed"`
	// Dropped counts records rejected by a full queue.
	Dropped   int64     `json:"dropped"`
	LastError string    `json:"last_error,omitempty"`
	LastOK    time.Time `json:"last_ok,omitempty"`
}

// OTLPExporter ships committed audit rows to an OTLP/HTTP logs endpoint as
// JSON. It has its own queue, so a slow or unreachable collector never delays
// database writes or requests; when the queue is full, records are dropped and
// counted.
type OTLPExporter struct {
	cfg      OTLPConfig
	log      *slog.Logger
	client   *http.Client
	resource otlpResource
	scope    otlpScope
	queue    chan Entry
	exported atomic.Int64
	failed   atomic.Int64
	dropped  atomic.Int64
	mu       sync.Mutex
	lastErr  string
	lastOK   time.Time
	stopOnce sync.Once
	stopCh   chan struct{}
	doneCh   chan struct{}
	// sleep is swapped in tests to skip retry backoff.
	sleep func(context.Context, time.Duration) bool
}

// NewOTLPExporter starts an exporter. Call Stop to flush on shutdown.
func NewOTLPExporter(cfg OTLPConfig) *OTLPExporter {
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = 256
	}
	if cfg.FlushInterval <= 0 {
		cfg.FlushInterval = 2 * time.Second
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 10 * time.Second
	}
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = 8192
	}
	if cfg.MaxRetries <= 0 {
		cfg.MaxRetries = 3
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Scope == "" {
		cfg.Scope = scopeName
	}
	client := cfg.Client
	if client == nil {
		client = &http.Client{Timeout: cfg.Timeout}
	}
	e := &OTLPExporter{
		cfg:      cfg,
		log:      cfg.Logger,
		client:   client,
		resource: otlpResource{Attributes: stringAttrs(cfg.Resource)},
		scope:    otlpScope{Name: cfg.Scope, Version: cfg.ScopeVersion},
		queue:    make(chan Entry, cfg.QueueSize),
		stopCh:   make(chan struct{}),
		doneCh:   make(chan struct{}),
		sleep:    sleepCtx,
	}
	go e.run()
	return e
}

// Endpoint is the logs URL records are sent to.
func (e *OTLPExporter) Endpoint() string { return e.cfg.URL }

// Enqueue queues committed rows for export without blocking.
func (e *OTLPExporter) Enqueue(entries []Entry) {
	for _, en := range entries {
		select {
		case e.queue <- en:
		default:
			e.dropped.Add(1)
		}
	}
}

// Stop flushes the queue, bounded by deadline.
func (e *OTLPExporter) Stop(deadline time.Duration) {
	e.stopOnce.Do(func() { close(e.stopCh) })
	select {
	case <-e.doneCh:
	case <-time.After(deadline):
		e.log.Warn("OTLP exporter drain timed out", "scope", e.scope.Name, "pending", len(e.queue))
	}
}

// Stats returns a snapshot of the exporter's counters.
func (e *OTLPExporter) Stats() ExporterStats {
	e.mu.Lock()
	defer e.mu.Unlock()
	return ExporterStats{
		Endpoint:  e.cfg.URL,
		Queued:    len(e.queue),
		Exported:  e.exported.Load(),
		Failed:    e.failed.Load(),
		Dropped:   e.dropped.Load(),
		LastError: e.lastErr,
		LastOK:    e.lastOK,
	}
}

func (e *OTLPExporter) run() {
	defer close(e.doneCh)
	ticker := time.NewTicker(e.cfg.FlushInterval)
	defer ticker.Stop()
	batch := make([]Entry, 0, e.cfg.BatchSize)
	// ctx is cancelled on stop so a retry backoff does not hold shutdown.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	flush := func() {
		if len(batch) == 0 {
			return
		}
		e.export(ctx, batch)
		batch = batch[:0]
	}
	for {
		select {
		case <-e.stopCh:
			// Final drain: with ctx cancelled, export makes one attempt per
			// batch and skips the backoff.
			cancel()
			for {
				select {
				case en := <-e.queue:
					batch = append(batch, en)
					if len(batch) >= e.cfg.BatchSize {
						e.export(ctx, batch)
						batch = batch[:0]
					}
				default:
					if len(batch) > 0 {
						e.export(ctx, batch)
					}
					return
				}
			}
		case <-ticker.C:
			flush()
		case en := <-e.queue:
			batch = append(batch, en)
			if len(batch) >= e.cfg.BatchSize {
				flush()
			}
		}
	}
}

// export sends one batch, retrying transient failures with exponential
// backoff (honouring Retry-After) while ctx is live.
func (e *OTLPExporter) export(ctx context.Context, batch []Entry) {
	body, err := e.encode(batch)
	if err != nil {
		e.fail(len(batch), err)
		return
	}
	backoff := 500 * time.Millisecond
	for attempt := 0; ; attempt++ {
		retryAfter, err := e.post(body)
		if err == nil {
			e.exported.Add(int64(len(batch)))
			e.mu.Lock()
			e.lastErr, e.lastOK = "", time.Now().UTC()
			e.mu.Unlock()
			return
		}
		var perm permanentError
		if errors.As(err, &perm) || attempt >= e.cfg.MaxRetries || ctx.Err() != nil {
			e.fail(len(batch), err)
			return
		}
		wait := backoff + time.Duration(rand.N(int64(backoff/2+1)))
		if retryAfter > 0 {
			wait = min(retryAfter, 60*time.Second)
		}
		if !e.sleep(ctx, wait) {
			e.fail(len(batch), err)
			return
		}
		backoff = min(backoff*2, 8*time.Second)
	}
}

func (e *OTLPExporter) fail(n int, err error) {
	e.failed.Add(int64(n))
	e.mu.Lock()
	e.lastErr = err.Error()
	e.mu.Unlock()
	e.log.Warn("OTLP export failed", "scope", e.scope.Name, "records", n, "err", err)
}

type permanentError struct{ error }

// post sends one request. It returns the server's Retry-After on a retryable
// status, and a permanentError for statuses not worth retrying.
func (e *OTLPExporter) post(body []byte) (time.Duration, error) {
	var payload io.Reader = bytes.NewReader(body)
	if e.cfg.Gzip {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		_, _ = zw.Write(body)
		_ = zw.Close()
		payload = &buf
	}
	ctx, cancel := context.WithTimeout(context.Background(), e.cfg.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.cfg.URL, payload)
	if err != nil {
		return 0, permanentError{err}
	}
	req.Header.Set("Content-Type", "application/json")
	if e.cfg.Gzip {
		req.Header.Set("Content-Encoding", "gzip")
	}
	for k, v := range e.cfg.Headers {
		req.Header.Set(k, v)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return 0, nil
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusBadGateway ||
		resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusGatewayTimeout:
		return parseRetryAfter(resp.Header.Get("Retry-After")), fmt.Errorf("collector returned %s", resp.Status)
	default:
		return 0, permanentError{fmt.Errorf("collector returned %s", resp.Status)}
	}
}

func parseRetryAfter(v string) time.Duration {
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}
