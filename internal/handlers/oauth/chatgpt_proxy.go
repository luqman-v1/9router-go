package oauth

import (
	"context"
	"net/http"

	"9router/proxy/internal/handlerutil"
)

// ChatGPT (SIWC) fixed-port loopback proxy on 127.0.0.1:1456.
//
// The authorize redirect must be the literal loopback URI
// http://127.0.0.1:1456/auth/callback — OpenAI validates redirect_uri at the
// authorize step and rejects a dashboard-derived callback — and the token
// exchange needs the client_id ChatGPT issues in that redirect, so the
// listener completes the exchange server-side, exactly like the Codex
// listener on 1455. Two listeners, two ports: a login for one provider never
// depends on the other's port being free.
var chatgptLoopback = &codexProxy{port: chatgptFixedPort, sessions: map[string]*codexSession{}}

// chatgptExchangeFn runs the SIWC exchange for a loopback callback. The
// client id comes from the callback redirect; when it is absent (a raw JWT
// paste path never registers a session, so only a genuine callback can land
// here) the retained registration is the fallback.
func (h *OAuthHandler) chatgptExchangeFn(state string) func(ctx context.Context, code string, sess *codexSession) (pkceExchangeResult, *exchangeError) {
	return func(ctx context.Context, code string, sess *codexSession) (pkceExchangeResult, *exchangeError) {
		clientID := sess.clientID
		if clientID == "" {
			clientID = retainedChatGptClientID(h)
		}
		if clientID == "" {
			return pkceExchangeResult{}, exchangeFail(http.StatusBadRequest,
				"ChatGPT did not return an issued client id; start sign-in again")
		}
		cfg := pkceProviders["chatgpt"]
		ex := &pkceExchange{
			cfg:          cfg,
			provider:     "chatgpt",
			code:         code,
			codeVerifier: sess.codeVerifier,
			state:        state,
			name:         sess.name,
			redirectURI:  sess.redirectURI,
			clientID:     clientID,
			nonce:        sess.nonce,
			tokenURL:     cfg.tokenURL,
		}
		res, fail := h.completePKCEExchange(ctx, ex)
		if fail != nil {
			return pkceExchangeResult{}, fail
		}
		return res, nil
	}
}

// chatgptReauthorizeFn renews one spent attempt: a fresh verifier and nonce
// on the same state and the same registration (upstream startChatGptProxy's
// invalid_grant retry).
func (h *OAuthHandler) chatgptReauthorizeFn() func(sess *codexSession) (string, error) {
	return func(sess *codexSession) (string, error) {
		cfg := pkceProviders["chatgpt"]
		verifier := pkceVerifier()
		nonce := chatgptNonce()
		authURL := chatgptAuthorizeURL(cfg.authorizeURL, sess.clientID, sess.redirectURI,
			sess.state, sha256Base64(verifier), nonce, cfg.scope, cfg.exchangeResource)
		sess.codeVerifier = verifier
		sess.nonce = nonce
		return authURL, nil
	}
}

// HandleChatGptStartProxy starts the fixed-port loopback listener and
// registers the pending login. The client_id OpenAI will issue is only known
// once the callback arrives, so the registration here carries the verifier
// and the nonce.
// GET /api/oauth/chatgpt/start-proxy?app_port=&state=&code_verifier=&redirect_uri=&nonce=&name=
func (h *OAuthHandler) HandleChatGptStartProxy(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	appPort := q.Get("app_port")
	if appPort == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing app_port")
		return
	}
	state := q.Get("state")
	if state == "" || q.Get("code_verifier") == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing state or code_verifier")
		return
	}
	redirectURI := q.Get("redirect_uri")
	if redirectURI != chatgptRedirectURI {
		// The registered redirect URI is the only value OpenAI accepts;
		// honoring anything else produces invalid_authorize_request.
		handlerutil.WriteJSONError(w, http.StatusBadRequest,
			"chatgpt redirect_uri must be "+chatgptRedirectURI)
		return
	}

	err := chatgptLoopback.start(appPort, h.chatgptExchangeFn(state), h.chatgptReauthorizeFn())
	if err != nil {
		reason := "start_failed"
		if isAddrInUse(err) {
			reason = "port_busy"
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"success": false, "reason": reason})
		return
	}
	chatgptLoopback.registerNonce(state, q.Get("code_verifier"), redirectURI, q.Get("name"), q.Get("nonce"))
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"success": true, "serverSide": true, "port": chatgptFixedPort})
}

// HandleChatGptPollStatus reports how the pending login is progressing.
// GET /api/oauth/chatgpt/poll-status?state=
func (h *OAuthHandler) HandleChatGptPollStatus(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	if state == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing state")
		return
	}
	sess, ok := chatgptLoopback.lookup(state)
	if !ok {
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": "unknown"})
		return
	}
	if sess.status != "done" && sess.status != "error" {
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": sess.status})
		return
	}
	chatgptLoopback.clear(state)
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"status":       sess.status,
		"connectionId": sess.connectionID,
		"email":        sess.email,
		"error":        sess.errMsg,
	})
}

// HandleChatGptStopProxy tears the loopback listener down when the user
// closes the OAuth modal before completing the login.
// GET /api/oauth/chatgpt/stop-proxy
func (h *OAuthHandler) HandleChatGptStopProxy(w http.ResponseWriter, r *http.Request) {
	chatgptLoopback.stop()
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"success": true})
}
