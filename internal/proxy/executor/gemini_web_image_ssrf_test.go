package executor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"9router/proxy/internal/proxy"
)

// geminiWebTestImage is a byte string that reads as a PNG to both the upload
// and a content sniff, so a resolved image is never rejected for its shape.
var geminiWebTestImage = []byte("\x89PNG\r\n\x1a\n" + "0000000000")

// TestGeminiWebResolveImageRefusesPrivateAddresses pins the pre-flight.
//
// The client names the image URL, so the router fetches it. Under the default
// ALLOW_PRIVATE_NETWORKING (unset = allowed) the dialer's socket-level guard is
// skipped, so this check is what refuses loopback, RFC1918, link-local, the
// cloud metadata endpoint and the CGNAT range before a dial is made.
func TestGeminiWebResolveImageRefusesPrivateAddresses(t *testing.T) {
	for _, target := range []string{
		"http://127.0.0.1/img.png",
		"http://127.0.0.254/img.png",
		"http://10.0.0.1/internal.png",
		"http://192.168.1.1/admin.png",
		"http://172.16.0.5/infra.png",
		"http://169.254.169.254/latest/meta-data/",
		"http://100.64.0.1/metadata.png",
		"http://[::1]/image.png",
		"http://[fe80::1]/link-local.png",
		"http://localhost/private.png",
	} {
		t.Run(target, func(t *testing.T) {
			// No configured origin: the URL is caller-controlled, which is
			// the shape every chat request has.
			if _, err := geminiWebResolveImage(context.Background(), geminiWebImageSource{URL: target}, ""); err == nil {
				t.Fatalf("geminiWebResolveImage(%q) must be refused, got nil error", target)
			} else if !strings.Contains(err.Error(), "SSRF") {
				t.Fatalf("refusal must name the SSRF guard, got: %v", err)
			}
		})
	}
}

// TestGeminiWebResolveImageNeverDialsReachableLoopback is the reachable
// control: a loopback server that really serves an image. A dead port proves
// nothing (it would fail anyway), so the server counts its dials and must
// record none.
func TestGeminiWebResolveImageNeverDialsReachableLoopback(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(geminiWebTestImage)
	}))
	defer server.Close()

	if _, err := geminiWebResolveImage(context.Background(), geminiWebImageSource{URL: server.URL + "/img.png"}, ""); err == nil {
		t.Fatalf("a reachable loopback image on %s must be refused, got nil error", server.URL)
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("the loopback image server received %d request(s), want 0", got)
	}
}

// TestGeminiWebImageRedirectGuardJudgesEveryHop pins the redirect policy.
//
// A public entry point that answers 302 to a private address is the other half
// of the same surface: the host the client named is checked, but the address
// the gateway is walked to must be checked too, on every hop.
func TestGeminiWebImageRedirectGuardJudgesEveryHop(t *testing.T) {
	private, err := url.Parse("http://169.254.169.254/latest/meta-data/")
	if err != nil {
		t.Fatalf("parse the private hop: %v", err)
	}
	request := &http.Request{URL: private}
	if err := geminiWebImageRedirectGuard(request, nil); err == nil {
		t.Fatal("a redirect onto the cloud metadata address must be refused, got nil error")
	} else if !strings.Contains(err.Error(), "redirect refused") {
		t.Fatalf("refusal must name the redirect policy, got: %v", err)
	}

	public, err := url.Parse("https://images.example.com/a.png")
	if err != nil {
		t.Fatalf("parse the public hop: %v", err)
	}
	if err := geminiWebImageRedirectGuard(&http.Request{URL: public}, []*http.Request{{URL: public}}); err != nil {
		t.Fatalf("a public hop must be followed, got: %v", err)
	}
}

// TestGeminiWebResolveImageRefusesARedirectIntoAPrivateRange walks the whole
// path through the real client: an image hosted on the connection's configured
// origin (so the first hop is allowed) answers 302 to a loopback server, and
// that server must never be reached.
func TestGeminiWebResolveImageRefusesARedirectIntoAPrivateRange(t *testing.T) {
	var privateHits atomic.Int32
	private := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		privateHits.Add(1)
		_, _ = w.Write([]byte("secret"))
	}))
	defer private.Close()

	entry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Redirect(w, &http.Request{}, private.URL+"/admin", http.StatusFound)
	}))
	defer entry.Close()

	// The entry point is the configured origin, so the request reaches it:
	// only the hop's target can refuse this fetch.
	if _, err := geminiWebResolveImage(context.Background(), geminiWebImageSource{URL: entry.URL + "/img.png"}, entry.URL); err == nil {
		t.Fatal("a redirect from the configured origin into a private range must be refused, got nil error")
	} else if !strings.Contains(err.Error(), "redirect refused") {
		t.Fatalf("refusal must come from the redirect policy, got: %v", err)
	}
	if got := privateHits.Load(); got != 0 {
		t.Fatalf("the redirect target received %d request(s), want 0", got)
	}
}

// TestGeminiWebResolveImageFetchesFromTheConfiguredOrigin is the control: an
// image served by the origin this connection was configured with is the
// operator's own host, and the guard must not change that.
func TestGeminiWebResolveImageFetchesFromTheConfiguredOrigin(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(geminiWebTestImage)
	}))
	defer server.Close()

	image, err := geminiWebResolveImage(context.Background(), geminiWebImageSource{URL: server.URL + "/img.png"}, server.URL)
	if err != nil {
		t.Fatalf("an image on the configured origin must be fetched, got: %v", err)
	}
	if image == nil {
		t.Fatal("a nil image with a nil error is a resolved image that was dropped")
	}
	if string(image.Data) != string(geminiWebTestImage) {
		t.Errorf("image bytes = %q, want the served bytes", image.Data)
	}
	if got := hits.Load(); got != 1 {
		t.Errorf("the configured origin received %d request(s), want 1", got)
	}
}

// TestGeminiWebConfiguredImageOriginMatchesSchemeHostAndPort keeps the
// exemption narrow: it is the origin the operator configured, so a host that
// merely shares a name or a port is still caller-controlled.
func TestGeminiWebConfiguredImageOriginMatchesSchemeHostAndPort(t *testing.T) {
	origin, err := url.Parse("http://127.0.0.1:40133")
	if err != nil {
		t.Fatalf("parse the configured origin: %v", err)
	}
	same, err := url.Parse("http://127.0.0.1:40133/img.png")
	if err != nil {
		t.Fatalf("parse the image URL: %v", err)
	}
	for name, target := range map[string]string{
		"other port":    "http://127.0.0.1:9/img.png",
		"other scheme":  "https://127.0.0.1:40133/img.png",
		"other host":    "http://localhost:40133/img.png",
		"host in path":  "http://127.0.0.1:40133@evil.example/img.png",
		"host in query": "http://evil.example/img.png?next=http://127.0.0.1:40133/",
	} {
		parsed, parseErr := url.Parse(target)
		if parseErr != nil {
			t.Fatalf("parse %s: %v", target, parseErr)
		}
		if geminiWebConfiguredImageOrigin(parsed, "http://127.0.0.1:40133") {
			t.Errorf("%s (%s) must not be treated as the configured origin", name, target)
		}
	}
	if !geminiWebConfiguredImageOrigin(same, "http://127.0.0.1:40133") {
		t.Error("an image on the configured origin must be exempt")
	}
	if !geminiWebConfiguredImageOrigin(origin, "http://127.0.0.1:40133/") {
		t.Error("a configured origin with a trailing slash must still match")
	}
	if geminiWebConfiguredImageOrigin(same, "") {
		t.Error("no configured origin means nothing is exempt")
	}
}

// TestGeminiWebRefusesACallerSuppliedImageURLOnTheTurn drives the lane end to
// end: a chat request whose image part names a reachable loopback server is
// refused before the turn is sent, and that server is never dialled.
func TestGeminiWebRefusesACallerSuppliedImageURLOnTheTurn(t *testing.T) {
	upstream := newGeminiWebFakeUpstream(t)
	upstream.streamBody = geminiWebStreamFixture("it is blue")
	server := withGeminiWebUpstream(t, upstream)

	var hits atomic.Int32
	image := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(geminiWebTestImage)
	}))
	defer image.Close()

	recorder := httptest.NewRecorder()
	err := ForwardGeminiWeb(recorder, &Request{
		Ctx:    context.Background(),
		Config: geminiWebTestConfig(server),
		Body: geminiWebTestBody(t, "gemini-3.1-flash-lite", "what colour?", map[string]any{
			"messages": []map[string]any{{
				"role": "user",
				"content": []map[string]any{
					{"type": "text", "text": "what colour?"},
					{"type": "image_url", "image_url": map[string]any{"url": image.URL + "/img.png"}},
				},
			}},
		}),
	})
	if err == nil {
		t.Fatalf("ForwardGeminiWeb() error = nil, want a refusal (body: %s)", recorder.Body.String())
	}
	if !strings.Contains(err.Error(), "SSRF") {
		t.Errorf("error = %v, want the refusal to name the SSRF guard", err)
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("the caller-supplied image server received %d request(s), want 0", got)
	}
	paths := upstream.callPaths()
	if slicesContains(paths, geminiWebStreamPath) {
		t.Errorf("the turn was streamed after a refused image, calls = %v", paths)
	}
}

// TestGeminiWebUploadsAnImageFromTheConfiguredOrigin is the end-to-end control.
//
// A provider node configured with its own base URL serves both the turn and
// the image: the guard is aimed at client input, so an image on that origin
// still resolves, uploads and travels with the turn.
func TestGeminiWebUploadsAnImageFromTheConfiguredOrigin(t *testing.T) {
	upstream := newGeminiWebFakeUpstream(t)
	upstream.streamBody = geminiWebStreamFixture("it is blue")
	upstream.uploadPath = "/contrib_service/ttl_1d/test"

	var imageHits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/img.png" {
			imageHits.Add(1)
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(geminiWebTestImage)
			return
		}
		upstream.ServeHTTP(w, r)
	}))
	defer server.Close()
	geminiWebSessionMu.Lock()
	geminiWebSessions = map[string]*geminiWebSession{}
	geminiWebSessionMu.Unlock()

	recorder := httptest.NewRecorder()
	err := ForwardGeminiWeb(recorder, &Request{
		Ctx:    context.Background(),
		Config: geminiWebTestConfig(server.URL),
		Body: geminiWebTestBody(t, "gemini-3.1-flash-lite", "what colour?", map[string]any{
			"messages": []map[string]any{{
				"role": "user",
				"content": []map[string]any{
					{"type": "text", "text": "what colour?"},
					{"type": "image_url", "image_url": map[string]any{"url": server.URL + "/img.png"}},
				},
			}},
		}),
	})
	if err != nil {
		t.Fatalf("ForwardGeminiWeb() error = %v, want the configured origin's image to be fetched (body: %s)", err, recorder.Body.String())
	}
	if got := imageHits.Load(); got != 1 {
		t.Errorf("the configured origin's image was fetched %d time(s), want 1", got)
	}
	paths := upstream.callPaths()
	if !slicesContains(paths, geminiWebUploadPath) {
		t.Errorf("upstream calls = %v, want an upload of the fetched image", paths)
	}
	inner := geminiWebInnerFromStream(t, upstream.body(geminiWebStreamPath))
	prompt, _ := inner[geminiWebSlotPrompt].([]any)
	if len(prompt) < 4 {
		t.Fatalf("the prompt slot carries %d members, want 4", len(prompt))
	}
	attachments, ok := prompt[3].([]any)
	if !ok || len(attachments) != 1 {
		t.Fatalf("the prompt slot's attachments = %v, want one", prompt[3])
	}
}

// TestGeminiWebImageClientGuardsBothTransports pins the transport each path
// dials with: a caller-supplied URL must not reach a private address even when
// the operator left ALLOW_PRIVATE_NETWORKING at its default, and every client
// carries the per-hop redirect policy.
func TestGeminiWebImageClientGuardsBothTransports(t *testing.T) {
	if !proxy.IsPrivateNetworkingAllowed() {
		t.Fatalf("this proof requires the default (ALLOW_PRIVATE_NETWORKING unset)")
	}
	clients := map[string]*http.Client{
		"caller-supplied":   geminiWebImageClient(),
		"configured origin": geminiWebConfiguredImageClient(),
	}
	for name, client := range clients {
		if client.CheckRedirect == nil {
			t.Errorf("%s client has no CheckRedirect policy, so a hop into a private range is followed", name)
		}
	}

	// The strict dialer on the caller-supplied client refuses a loopback
	// target at connect time even under the default ALLOW_PRIVATE_NETWORKING,
	// which is what closes the rebind window between the pre-flight lookup
	// and the dial. The configured-origin client keeps the operator's
	// transport and reaches the same address.
	for _, proxyEnv := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		t.Setenv(proxyEnv, "")
	}
	loopback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer loopback.Close()
	if _, err := geminiWebImageClient().Get(loopback.URL); err == nil {
		t.Error("the caller-supplied client reached a loopback address; the strict dialer must refuse it")
	}
	resp, err := geminiWebConfiguredImageClient().Get(loopback.URL)
	if err != nil {
		t.Fatalf("the configured-origin client could not reach the configured origin: %v", err)
	}
	_ = resp.Body.Close()
}
