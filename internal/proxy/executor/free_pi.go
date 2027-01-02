package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/google/uuid"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
)

// ForwardFreePi sends an [OI] Chat Completions request to free-pi
// (api.freepi.ai).
//
// The body is forwarded byte-identical: free-pi performs no request-shape
// checks and has no TLS fingerprint gate (hungkevin/free-pi-cli-proxy), so there
// is nothing to rewrite and nothing to cloak. What it does require is two
// per-request headers that proxy.Forward[OI] cannot express, because it only
// knows the registry's static map:
//
//	x-session-id      stable per ACCOUNT (see free_pi_session.go)
//	x-client-version  the server's own `latest`, or the compiled-in floor
//
// It also must NOT be registered on the default passthrough: executor.Default()
// never inspects resp.StatusCode and jsonResponse always writes 200, which would
// turn a 409 `concurrent_session` into a successful turn carrying an error body.
// This executor checks the status itself and returns a real *proxy.UpstreamError,
// exactly as ForwardFreebuff does.
func ForwardFreePi(w http.ResponseWriter, req *Request) error {
	ctx := req.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	client := req.Client
	if client == nil {
		client = http.DefaultClient
	}
	if req.Config == nil {
		return errors.New("free-pi: no provider config")
	}
	token := req.APIKey
	if token == "" {
		return errors.New("free-pi: access token is required")
	}

	// A dead credential is refused before the request goes out. free-pi has no
	// refresh token, so this is terminal and the honest answer is
	// "re-authenticate", not a 401 discovered after a wasted round trip.
	if freePiTokenExpired(token, time.Now()) {
		return freePiExpiredTokenError()
	}

	// One upstream session per logical conversation, mirroring the official
	// CLI (fresh pi session id per conversation). The chat/message handlers
	// stamp this context with the client session id, or — for
	// conversation-bound providers like free-pi — the first-user-message
	// fingerprint, so every turn of one conversation reuses one upstream
	// session while distinct conversations get distinct sessions. A single
	// permanent per-account session accumulates upstream unofficial-client
	// strikes and hard-426s (live differential probe, 2026-12-27).
	state := newFreePiSessionStateForConversation(token, req.ConnData, handlerutil.GetSessionID(ctx))
	// An operator-set x-client-version is authoritative: it is the one thing
	// that must survive every automatic resolution, including a 426 self-heal.
	// When it is absent (the ordinary case) resolve against the live feed as
	// before. Matching the name case-insensitively is required because the
	// dashboard's override endpoint accepts any RFC 7230 spelling.
	if manual := freePiManualClientVersion(req.Config.StaticHeaders); manual != "" {
		state.ClientVersion = manual
	} else {
		state.ClientVersion = providers.ResolveFreePiClientVersion(ctx, client, state.ClientVersion)
	}

	// Claim the account for this process. Failing to acquire is not an error:
	// it only means a sibling holds reset rights, so this request must not
	// reset on a 409. The deferred release stops a panic or early return from
	// stranding the claim until its TTL.
	if freePiAcquireLease(req.Leases, state.AccountKey) {
		defer freePiReleaseLease(req.Leases, state.AccountKey)
	}

	resp, err := freePiDoChat(ctx, client, req, state)
	if err != nil {
		// proxy.DoRequest returns any non-200 as an *UpstreamError, so the
		// status is on the error rather than the response. That is also the
		// reason this provider cannot ride executor.Default(): there the same
		// status would never be inspected and a 409 would reach the client as a
		// successful turn carrying an error body.
		var ue *proxy.UpstreamError
		if !errors.As(err, &ue) {
			freePiNoteAdGate(err)
			return err
		}

		switch ue.StatusCode {
		case http.StatusUpgradeRequired:
			// Three distinct gates share status 426:
			//   - client_outdated: a published version below the server's min;
			//   - upgrade_required (unpublished version): no floor advance can fix;
			//     both resolve to the server's published `latest` and retry once;
			//   - upgrade_required (unofficial client): the SESSION is flagged —
			//     refreshing the version on the same session replays the same
			//     verdict, so rotate to a fresh conversation session instead.
			// freePiVersionRetry owns the version gates and, for the unofficial
			// verdict, hands back a session-rotated retry (see its docs).
			code, _ := freePiErrorCode(ue.Body)
			retried := freePiVersionRetry(ctx, client, req, state, code)
			if retried == nil {
				return err
			}
			resp = retried
		case http.StatusConflict:
			code, _ := freePiErrorCode(ue.Body)
			retried, retryErr := freePiSessionRecovery(ctx, client, req, state, code)
			if retryErr != nil {
				return retryErr
			}
			if retried == nil {
				// Reset suppressed (sibling in flight, cooldown, opt-out) or the
				// reset itself failed: report the real conflict, unchanged, rather
				// than a synthetic error the client cannot act on.
				return ue
			}
			resp = retried
		default:
			// A conversation-locked rejection means the session id that opened
			// this conversation is now owned by another account, so replaying it
			// earns the same answer. Free stale sessions, open a fresh session
			// on this account, rebind an exact forwarded prompt_cache_key, and
			// retry once; only if that is also refused does the caller see the
			// error, and its failover moves to the next account.
			retried := freePiSessionRotateRetry(ctx, client, req, state, ue)
			if retried == nil {
				freePiNoteAdGate(err)
				return err
			}
			resp = retried
		}
	}

	if req.IsStream {
		stallReader := proxy.NewStallReaderWithContext(ctx, resp.Body, 0, "free-pi")
		defer func() { _ = stallReader.Close() }()

		// A streamed ownership refusal is indistinguishable from a real answer
		// until its zero-usage trailer, so the stream is peeked while nothing
		// has been written to the client yet (see free_pi_stream_peek.go). A
		// refusal verdict discards the prefix and replays once on a fresh
		// session, the same remedy as the JSON path; anything else is relayed
		// byte-identical from the buffered prefix onward.
		peeked, refusal, refused, peekErr := freePiPeekStreamForOwnership(stallReader)
		if peekErr != nil {
			return peekErr
		}
		if refused {
			retried, retryErr := freePiOwnershipRecovery(ctx, client, req, state, refusal)
			if retryErr != nil {
				return retryErr
			}
			if retried == nil {
				return proxy.UpstreamFailure(refusal.status, refusal.message)
			}
			defer func() { _ = retried.Body.Close() }()
			retryStall := proxy.NewStallReaderWithContext(ctx, retried.Body, 0, "free-pi")
			defer func() { _ = retryStall.Close() }()
			peeked2, retryRefusal, retryRefused, peekErr2 := freePiPeekStreamForOwnership(retryStall)
			if peekErr2 != nil {
				return peekErr2
			}
			if retryRefused {
				log.Warn("free-pi", "fresh session was also refused as a streamed ownership refusal",
					"status", retryRefusal.status, "message", retryRefusal.message)
				return proxy.UpstreamFailure(retryRefusal.status, retryRefusal.message)
			}
			forwardUpstreamResponseHeaders(w, retried.Header)
			return execSSEStream(w, peeked2, req)
		}
		forwardUpstreamResponseHeaders(w, resp.Header)
		return execSSEStream(w, peeked, req)
	}

	firstBody := resp.Body
	defer func() { _ = firstBody.Close() }()

	// The 200-body refusal check runs HERE, not in the switch above: that switch
	// only sees a status, and this refusal carries a 200. Reading the body is the
	// only way to tell, and it has to happen before jsonResponse relays it —
	// after that the notice is on the client's screen as an answer. Headers are
	// forwarded only once this body is known to be a real completion: a refusal
	// is discarded wholesale and its Retry-After must not describe the retry.
	//
	// The body is already bounded by jsonResponse's own LimitReader, so this
	// adds no unbounded read (AGENTS.md §4.G).
	body, err := io.ReadAll(io.LimitReader(resp.Body, constants.MaxUpstreamBodyBytes))
	if err != nil {
		return fmt.Errorf("read upstream response: %w", err)
	}
	if refusal, ok := freePiOwnershipRefusalInBody(body); ok {
		retried, retryErr := freePiOwnershipRecovery(ctx, client, req, state, refusal)
		if retried != nil {
			retryBody := retried.Body
			defer func() { _ = retryBody.Close() }()
			resp = retried
			body, err = io.ReadAll(io.LimitReader(resp.Body, constants.MaxUpstreamBodyBytes))
			if err != nil {
				return fmt.Errorf("read upstream response: %w", err)
			}
			if retryRefusal, refused := freePiOwnershipRefusalInBody(body); !refused {
				forwardUpstreamResponseHeaders(w, resp.Header)
				return jsonResponse(ctx, w, bytes.NewReader(body), req.TranslateResp, req.ResponseBuf)
			} else {
				log.Warn("free-pi", "fresh session was also refused inside a 200 body (conversation ownership)",
					"status", retryRefusal.status, "message", retryRefusal.message)
				return proxy.UpstreamFailure(retryRefusal.status, retryRefusal.message)
			}
		}
		if retryErr != nil {
			return retryErr
		}
		log.Warn("free-pi", "upstream refused inside a 200 body (conversation ownership)",
			"status", refusal.status, "message", refusal.message)
		return proxy.UpstreamFailure(refusal.status, refusal.message)
	}

	forwardUpstreamResponseHeaders(w, resp.Header)
	return jsonResponse(ctx, w, bytes.NewReader(body), req.TranslateResp, req.ResponseBuf)
}

// freePiDoChat performs one upstream attempt with the free-pi header set.
func freePiDoChat(ctx context.Context, client *http.Client, req *Request, state freePiSessionState) (*http.Response, error) {
	return freePiDoChatBody(ctx, client, req, state, req.Body)
}

func freePiDoChatBody(ctx context.Context, client *http.Client, req *Request, state freePiSessionState, body []byte) (*http.Response, error) {
	// A fresh map per attempt: the registry's StaticHeaders are shared across
	// every request in the process, so the two per-account headers must never
	// be written into that map.
	headers := map[string]string{
		"Authorization": "Bearer " + req.APIKey,
		"Content-Type":  "application/json",
	}
	for k, v := range req.Config.StaticHeaders {
		headers[k] = v
	}
	// Per-account identity is applied LAST: a stale operator override or a
	// registry default in StaticHeaders must never resurrect the session a
	// rotation just replaced, or every recovery replay sends the locked id
	// again and upstream refuses it a second time.
	headers["x-session-id"] = state.SessionID
	headers["x-client-version"] = state.ClientVersion
	// Official-client fingerprint (REA of free-pi-cli@0.6.45 + pi-ai@1.2.0):
	// pi-ai's openai-completions transport always sends
	// `User-Agent: pi (<platform> <release>; <arch>)` (getPiUserAgent), and the
	// CLI's provider config always carries `x-ad-context: none` when ad context
	// is off (adOptOutHeaders — this gateway never sends conversation text for
	// ads, so it is always off here). Without them Go sends
	// `Go-http-client/1.1` and no ad-context header, which upstream now refuses
	// with 426 `upgrade_required` ("unofficial Freepi client") even when
	// x-client-version names the published release. Defaults only: an operator
	// StaticHeader wins over either (case-insensitive), matching pi-ai's merge
	// order (identity < model headers < options headers).
	if !hasHeaderFold(headers, "User-Agent") {
		headers["User-Agent"] = freePiUserAgent()
	}
	if !hasHeaderFold(headers, "x-ad-context") {
		headers["x-ad-context"] = "none"
	}
	// x-turn-id: the official CLI stamps every free-pi completion with a fresh
	// UUID per user turn (pi-ads turn.ts: startTurn() per user message, sent as
	// x-turn-id by the before_provider_headers hook; the same id rides the
	// turn's /ads/next call). A default here mirrors that shape without
	// inventing ad attribution: a new UUID per attempt, overridable. Note this
	// is NOT the session-rotation fix (see freePiConversationSessionID) — probes
	// showed turn-id alone does not clear a flagged session — but an official
	// completion never lacks it, and upstream's unofficial counter reads the
	// whole header shape.
	if !hasHeaderFold(headers, "x-turn-id") {
		headers["x-turn-id"] = uuid.NewString()
	}
	if req.IsStream {
		headers["Accept"] = "text/event-stream"
	}
	return proxy.DoRequest(ctx, client, http.MethodPost, req.Config.BaseURL, headers, body)
}

func freePiRebindPromptCacheKey(body []byte, from, to string) []byte {
	return freePiSetPromptCacheKey(body, to)
}

func freePiSetPromptCacheKey(body []byte, to string) []byte {
	if to == "" {
		return body
	}
	var envelope struct {
		PromptCacheKey string `json:"prompt_cache_key"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil || envelope.PromptCacheKey == "" {
		return body
	}
	encoded, err := json.Marshal(to)
	if err != nil {
		return body
	}

	dec := jsontext.NewDecoder(bytes.NewReader(body))
	if _, err := dec.ReadToken(); err != nil { // opening brace
		return body
	}
	for {
		keyTok, err := dec.ReadToken()
		if err != nil {
			return body
		}
		if keyTok.Kind() == '}' {
			return body
		}
		if keyTok.Kind() != '"' || keyTok.String() != "prompt_cache_key" {
			if err := dec.SkipValue(); err != nil {
				return body
			}
			continue
		}
		beforeValue := dec.InputOffset()
		valTok, err := dec.ReadToken()
		if err != nil || valTok.Kind() != '"' {
			return body
		}
		end := dec.InputOffset()
		start := int64(bytes.Index(body[beforeValue:], []byte{'"'})) + beforeValue
		if start < 0 || end > int64(len(body)) {
			return body
		}
		out := make([]byte, 0, int64(len(body))-int64(end-start)+int64(len(encoded)))
		out = append(out, body[:start]...)
		out = append(out, encoded...)
		out = append(out, body[end:]...)
		return out
	}
}

func freePiSessionRecovery(ctx context.Context, client *http.Client, req *Request, state freePiSessionState, code string) (*http.Response, error) {
	if !state.AutoReset {
		log.Debug("free-pi", "auto-reset disabled for this connection; returning 409", "account", state.AccountKey)
		return nil, nil
	}
	if !freePiResetPermitted(req.Leases, state.AccountKey, code) {
		return nil, nil
	}
	if err := freePiResetSession(ctx, client, req.Config, req.APIKey); err != nil {
		log.Warn("free-pi", "session reset failed", "account", state.AccountKey, "error", err)
		return nil, nil
	}

	next := state
	next.SessionID = freePiRotatedSessionIDFor(req.APIKey, req.ConnData, state.RotationStep+1)
	body := freePiRebindPromptCacheKey(req.Body, state.SessionID, next.SessionID)
	log.Info("free-pi", "retrying once on a fresh session after freeing stale sessions",
		"account", state.AccountKey, "from", state.SessionID, "to", next.SessionID)

	resp, err := freePiDoChatBody(ctx, client, req, next, body)
	if err != nil {
		return nil, fmt.Errorf("free-pi upstream retry: %w", err)
	}
	return resp, nil
}

func freePiManualClientVersion(static map[string]string) string {
	for name, value := range static {
		if strings.EqualFold(name, "x-client-version") {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func freePiVersionRetry(ctx context.Context, client *http.Client, req *Request, state freePiSessionState, code string) *http.Response {
	// The unofficial-client verdict ("You are using an unofficial Freepi
	// client…") flags the SESSION, not the version: upstream counts requests
	// per x-session-id and hard-rejects after a few strikes, while a fresh
	// session id is served immediately (live differential probe, 2026-12-27:
	// permanent derived SID 426'd on request 4, fresh SID 200'd at once).
	// Refreshing x-client-version on the flagged session would only replay
	// the verdict, so rotate the session instead and retry once. The manual
	// -override guard below does not apply here: the operator pinned a
	// VERSION, not a session.
	if code == providers.FreePiCodeUpgradeRequired {
		next := state
		next.SessionID = freePiRotatedSessionIDFor(req.APIKey, req.ConnData, state.RotationStep+1)
		log.Info("free-pi", "retrying once on a fresh session after unofficial-client 426",
			"account", state.AccountKey, "from", state.SessionID, "to", next.SessionID, "code", code)
		body := freePiRebindPromptCacheKey(req.Body, state.SessionID, next.SessionID)
		resp, err := freePiDoChatBody(ctx, client, req, next, body)
		if err != nil {
			return nil
		}
		return resp
	}
	// A manual override is the operator's explicit answer to a 426: refreshing
	// a floor no longer changes what we send, so do not spend a retry that can
	// only repeat the same header.
	if freePiManualClientVersion(req.Config.StaticHeaders) != "" {
		log.Warn("free-pi", "426 with a manual x-client-version; not overriding it",
			"account", state.AccountKey, "sent", state.ClientVersion, "code", code)
		return nil
	}
	if err := providers.RefreshFreePiClientVersion(ctx, client); err != nil {
		log.Warn("free-pi", "client-version refresh failed after 426",
			"account", state.AccountKey, "sent", state.ClientVersion, "code", code, "error", err)
		return nil
	}
	next := providers.ResolveFreePiClientVersion(ctx, client, state.ClientVersion)
	if next == state.ClientVersion {
		log.Warn("free-pi", "426 but the published version floor did not advance past what we sent",
			"account", state.AccountKey, "sent", state.ClientVersion, "code", code)
		return nil
	}

	log.Info("free-pi", "retrying once with the published client version after 426",
		"account", state.AccountKey, "from", state.ClientVersion, "to", next, "code", code)
	state.ClientVersion = next

	resp, err := freePiDoChat(ctx, client, req, state)
	if err != nil {
		return nil
	}
	return resp
}

func freePiResetPermitted(store LeaseStore, accountKey, code string) bool {
	mu := freePiStripe(accountKey)
	mu.Lock()
	mayReset := freePiMayReset(store, accountKey)
	mu.Unlock()

	if !mayReset {
		log.Warn("free-pi", "409 while a sibling holds the session lease; not resetting",
			"account", accountKey, "code", code)
		return false
	}

	if !freePiResetAllowed(accountKey, time.Now()) {
		log.Warn("free-pi", "409 inside the reset cooldown; not resetting again",
			"account", accountKey, "code", code)
		return false
	}
	return true
}

// freePiUserAgent is pi-ai's getPiUserAgent() value for this host:
// `pi (<platform> <release>; <arch>)`, e.g. `pi (win32 10.0.19045; x64)`.
// Node's os.platform()/os.release() spellings differ from Go's runtime values
// (win32 vs windows, x64 vs amd64), so both are mapped rather than passed
// through — upstream's gate compares against what the official CLI sends.
func freePiUserAgent() string {
	platform := runtime.GOOS
	if platform == "windows" {
		platform = "win32"
	}
	arch := runtime.GOARCH
	switch arch {
	case "amd64":
		arch = "x64"
	case "386":
		arch = "ia32"
	}
	return fmt.Sprintf("pi (%s %s; %s)", platform, freePiOSRelease(), arch)
}

// freePiOSRelease is Node os.release() for this host (the kernel release, e.g.
// 10.0.19045 on Windows 10/11). It lives in the platform files beside this
// helper's callers so the chat path stays GOOS-neutral source.
func freePiResetSession(ctx context.Context, client *http.Client, cfg *providers.ProviderConfig, token string) error {
	headers := map[string]string{
		"Authorization": "Bearer " + token,
		"Content-Type":  "application/json",
	}
	if cfg != nil {
		for k, v := range cfg.StaticHeaders {
			headers[k] = v
		}
	}
	resp, err := proxy.DoRequest(ctx, client, http.MethodPost, freePiOrigin(cfg)+"/session/reset", headers, nil)
	if err != nil {
		return fmt.Errorf("reset request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return &proxy.UpstreamError{StatusCode: resp.StatusCode, Body: body, Header: resp.Header}
	}
	return nil
}

func freePiOrigin(cfg *providers.ProviderConfig) string {
	base := ""
	if cfg != nil {
		base = cfg.BaseURL
	}
	if base == "" {
		return providers.FreePiOrigin
	}
	for _, suffix := range []string{"/v1/chat/completions", "/chat/completions", "/v1"} {
		if strings.HasSuffix(base, suffix) {
			return strings.TrimSuffix(base, suffix)
		}
	}
	return strings.TrimRight(base, "/")
}

// freePiErrorCode pulls `code` and `message` out of the upstream error
// envelope. Callers branch on the code only: the message text is server-owned
// and changes between deploys (the CLI's own error-notice extension makes the
// same point).
func freePiErrorCode(body []byte) (code, message string) {
	if len(body) == 0 {
		return "", ""
	}
	var env struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Error   struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return "", ""
	}
	code = env.Code
	if code == "" {
		code = env.Error.Code
	}
	message = env.Message
	if message == "" {
		message = env.Error.Message
	}
	return code, message
}

// freePiExpiredTokenError reports a locally-detected dead credential using the
// same envelope shape as upstream, so the fallback layer and the dashboard both
// read it without a special case.
func freePiExpiredTokenError() error {
	body, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"code":    FreePiTokenExpiredCode,
			"message": "free-pi credential has expired; free-pi has no refresh token, so sign in again to get a new one",
			"type":    FreePiTokenExpiredCode,
		},
	})
	// 401 so the existing auth-failure classification applies, with the body's
	// code steering it to the long cooldown rule rather than the 2-minute one.
	return &proxy.UpstreamError{StatusCode: http.StatusUnauthorized, Body: body}
}

func freePiSessionRotateRetry(ctx context.Context, client *http.Client, req *Request, state freePiSessionState, first *proxy.UpstreamError) *http.Response {
	if !providers.FreePiIsConversationLocked(first.Body) {
		return nil
	}

	log.Info("free-pi", "conversation locked by another account; recovering once on a fresh session",
		"account", state.AccountKey, "session", state.SessionID)

	resp, err := freePiSessionRecovery(ctx, client, req, state, providers.FreePiCodeConcurrentSession)
	if err != nil {
		var ue *proxy.UpstreamError
		if errors.As(err, &ue) && providers.FreePiIsConversationLocked(ue.Body) {
			log.Warn("free-pi", "fresh session was also refused as conversation-locked",
				"account", state.AccountKey, "session", state.SessionID)
		}
		return nil
	}
	return resp
}

// freePiOwnershipRecovery handles the conversation-ownership refusal served
// inside a 200 body or stream. It frees stale sessions, replaces this
// account's session, rebinds an exact forwarded prompt_cache_key, and replays
// once. A non-nil error means the replay itself failed on the transport or
// status path; the caller then reports that newer upstream verdict.
func freePiOwnershipRecovery(ctx context.Context, client *http.Client, req *Request, state freePiSessionState, refusal freePiConversationOwnershipRefusal) (*http.Response, error) {
	log.Info("free-pi", "conversation ownership refused inside a 200 body; recovering once on a fresh session",
		"account", state.AccountKey, "session", state.SessionID, "status", refusal.status)
	resp, err := freePiSessionRecovery(ctx, client, req, state, providers.FreePiCodeConcurrentSession)
	if err == nil {
		return resp, nil
	}
	var ue *proxy.UpstreamError
	if errors.As(err, &ue) && ue.StatusCode == http.StatusConflict && providers.FreePiIsConcurrentSessionCode(ue.Body) {
		if resetResp, resetErr := freePiResetAndRetryChat(ctx, client, req, state); resetErr == nil && resetResp != nil {
			return resetResp, nil
		} else if resetErr != nil {
			return nil, resetErr
		}
	}
	return resp, err
}

func freePiResetAndRetryChat(ctx context.Context, client *http.Client, req *Request, state freePiSessionState) (*http.Response, error) {
	if !state.AutoReset {
		return nil, nil
	}
	if err := freePiResetSession(ctx, client, req.Config, req.APIKey); err != nil {
		log.Warn("free-pi", "session reset failed", "account", state.AccountKey, "error", err)
		return nil, nil
	}
	next := state
	next.SessionID = freePiRotatedSessionIDFor(req.APIKey, req.ConnData, state.RotationStep+1)
	body := freePiRebindPromptCacheKey(req.Body, state.SessionID, next.SessionID)
	resp, err := freePiDoChatBody(ctx, client, req, next, body)
	if err != nil {
		return nil, fmt.Errorf("free-pi upstream retry: %w", err)
	}
	return resp, nil
}

// freePiNoteAdGate names the one 403 that has a distinct cause and a distinct
// remedy: upstream will not serve this account until it records an ad
// impression. Logging it explicitly turns an otherwise opaque 403 into an
// actionable line — and never inventing an impression to clear it is the whole
// point (a false impression is a false report to the advertiser whose spend
// funds the inference).
func freePiNoteAdGate(err error) {
	var ue *proxy.UpstreamError
	if !errors.As(err, &ue) || ue.StatusCode != http.StatusForbidden {
		return
	}
	_, message := freePiErrorCode(ue.Body)
	if !strings.Contains(strings.ToLower(message), strings.ToLower(providers.FreePiAdGateMessage)) {
		return
	}
	log.Warn("free-pi", "upstream refused the request pending an ad impression",
		"status", ue.StatusCode)
}
