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
	"strings"
	"time"

	"9router/proxy/internal/constants"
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

	state := newFreePiSessionState(token, req.ConnData)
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
			// Two distinct gates share status 426:
			//   - client_outdated: a published version below the server's min;
			//   - upgrade_required: an UNPUBLISHED version ("not an official
			//     release"), which no floor advance can fix.
			// Both resolve to the server's published `latest` and retry once.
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

	defer func() { _ = resp.Body.Close() }()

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
			resp = retried
			defer func() { _ = resp.Body.Close() }()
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

// freePiDoChatBody is freePiDoChat with an explicit attempt body. Ordinary
// attempts pass req.Body unchanged; owned-session recovery passes a copy
// whose forwarded prompt_cache_key has been rebound to the replacement
// session. Deriving the session variant alone is insufficient when a client
// has already placed the original session id in that body field.
func freePiDoChatBody(ctx context.Context, client *http.Client, req *Request, state freePiSessionState, body []byte) (*http.Response, error) {
	// A fresh map per attempt: the registry's StaticHeaders are shared across
	// every request in the process, so the two per-account headers must never
	// be written into that map.
	headers := map[string]string{
		"Authorization":    "Bearer " + req.APIKey,
		"Content-Type":     "application/json",
		"x-session-id":     state.SessionID,
		"x-client-version": state.ClientVersion,
	}
	if req.IsStream {
		headers["Accept"] = "text/event-stream"
	}
	for k, v := range req.Config.StaticHeaders {
		headers[k] = v
	}
	return proxy.DoRequest(ctx, client, http.MethodPost, req.Config.BaseURL, headers, body)
}

// freePiRebindPromptCacheKey replaces a top-level prompt_cache_key only when
// it is exactly the session being replaced. All other bytes remain untouched.
func freePiRebindPromptCacheKey(body []byte, from, to string) []byte {
	if from == "" || to == "" || from == to {
		return body
	}
	var envelope struct {
		PromptCacheKey string `json:"prompt_cache_key"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil || envelope.PromptCacheKey != from {
		return body
	}
	encoded, err := json.Marshal(to)
	if err != nil {
		return body
	}

	// Locate the value structurally at depth one. A byte search for the key
	// could instead find the same text inside a prompt string and corrupt
	// user content.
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
		if err != nil || valTok.Kind() != '"' || valTok.String() != from {
			return body
		}
		end := dec.InputOffset()
		start := int64(bytes.Index(body[beforeValue:], []byte{'"'})) + beforeValue
		if start < 0 || end > int64(len(body)) {
			return body
		}
		out := make([]byte, 0, len(body)-int(end-start)+len(encoded))
		out = append(out, body[:start]...)
		out = append(out, encoded...)
		out = append(out, body[end:]...)
		return out
	}
}

// freePiSessionRecovery frees stale sessions once under the existing lease
// and cooldown gates, derives a fresh session, rebinds an exact forwarded
// prompt_cache_key, and makes one replay. Reset failure or a suppressed gate
// leaves the caller to report the original verdict.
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

// freePiManualClientVersion returns the operator's x-client-version override,
// if any. The dashboard's provider override ends up in StaticHeaders; the
// lookup must ignore case so `X-Client-Version` and `x-client-version` are the
// same knob. Empty means "no override" and the automatic resolver stays in
// charge.
func freePiManualClientVersion(static map[string]string) string {
	for name, value := range static {
		if strings.EqualFold(name, "x-client-version") {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// freePiVersionRetry handles a 426 from either free-pi client-version gate.
// It refreshes the snapshot, resolves the header against the published `latest`
// (the only version the official CLI would have sent), and retries exactly once.
//
// It returns nil when the retry cannot help — the refresh failed, or the
// resolved header is unchanged and the server already told us this exact
// version is unacceptable — and the caller then reports the original 426.
func freePiVersionRetry(ctx context.Context, client *http.Client, req *Request, state freePiSessionState, code string) *http.Response {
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
	if next == state.ClientVersion && code != providers.FreePiCodeUpgradeRequired {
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

// freePiResetPermitted is the reset gate: lease ownership, then cooldown.
//
// The lease check and the cooldown check are separate on purpose. The lease
// answers "is a sibling driving this account right now?"; the cooldown answers
// "did we already try this recently?". Both must pass, and the lease mutex is
// released before the network call so a slow reset cannot block the stripe.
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

// freePiResetSession calls POST /session/reset, which releases the caller's
// OTHER sessions — the same operation free-pi-cli exposes as
// /close-other-session.
//
// `released:false` is success: it means there was nothing to release, which is
// exactly the outcome the caller wanted.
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

// freePiOrigin derives the API root from the configured chat endpoint, so an
// operator pointing the provider at a stub or a mirror moves the sibling routes
// (/session/reset, /ads/*, /client-version) with it instead of silently reaching
// production.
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

// freePiConversationLocked reports whether upstream refused because the
// conversation belongs to a different account.
//
// free-pi binds a conversation to the session id that opened it, and the
// refusal text says so. It is a per-conversation property rather than a
// credential or quota verdict: the account is healthy, the request is fine, and
// the only thing wrong is that this session id has been seen on a conversation
// another account now owns. The remedy is therefore a different session id, not
// a cooldown and not a reset.
//
// Matched on the server's stable nouns ("conversation", "another session") and
// deliberately not on the status code: the refusal has been observed as a 403
// with prose in the body, and a status-only test would let a differently-coded
// spelling through.
func freePiConversationLocked(ue *proxy.UpstreamError) bool {
	if ue == nil {
		return false
	}
	body := strings.ToLower(string(ue.Body))
	if !strings.Contains(body, "conversation") {
		return false
	}
	return strings.Contains(body, "another") || strings.Contains(body, "different") ||
		strings.Contains(body, "belongs to") || strings.Contains(body, "not allowed")
}

// freePiSessionRotateRetry handles the conversation-locked refusal: it advances
// this account to a fresh session id and replays the request once.
//
// The retry is in-process rather than persisted, matching how the 409 path
// treats state: the rotation step is a property of the request, and a step
// written to the connection row on the request path would be a database write
// per refused turn. The derived variant is still stable for the life of the
// process, which is what stops two requests on the same conversation from
// fighting over one id.
//
// Returns nil when the retry cannot help or also failed, leaving the caller to
// report the original refusal.
func freePiSessionRotateRetry(ctx context.Context, client *http.Client, req *Request, state freePiSessionState, first *proxy.UpstreamError) *http.Response {
	if !freePiConversationLocked(first) {
		return nil
	}

	log.Info("free-pi", "conversation locked by another account; recovering once on a fresh session",
		"account", state.AccountKey, "session", state.SessionID)

	resp, err := freePiSessionRecovery(ctx, client, req, state, providers.FreePiCodeConcurrentSession)
	if err != nil {
		var ue *proxy.UpstreamError
		if errors.As(err, &ue) && freePiConversationLocked(ue) {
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

// freePiResetAndRetryChat is the one-slot recovery used when a fresh derived
// session itself hits the concurrent-session cap. The preceding recovery has
// already passed the lease and cooldown gates for this request, so this leg
// must not consume a second cooldown decision; it makes the single reset
// that frees a slot and replays once.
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
