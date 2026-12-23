package dashboard

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"net/http"
	"net/url"
	"strings"

	"9router/proxy/internal/browsercookies"
	"9router/proxy/internal/proxy/executor"
)

const deepSeekUsersCurrentURL = "https://chat.deepseek.com/api/v0/users/current"

func deepSeekWebHeaders() map[string]string {
	return executor.DeepSeekBrowserHeaders()
}

func validateDeepSeekWeb(ctx context.Context, apiKey string, providerData map[string]any) validateOutcome {
	token := executor.DeepSeekUserToken(apiKey)
	if token == "" {
		return validateOutcome{supported: true,
			message: "Missing userToken — paste the value from chat.deepseek.com DevTools → Application → Local Storage → userToken"}
	}

	headers := deepSeekWebHeaders()
	headers["authorization"] = "Bearer " + token
	// deepSeekCookie is the site's own session header. A paste can be a
	// Cookie-Editor JSON export, so render it through the shared normalizer
	// rather than trimming alone; a malformed export is reported instead of
	// sent to the site as a header it cannot read.
	if cookie, ok := providerData["deepSeekCookie"].(string); ok && strings.TrimSpace(cookie) != "" {
		normalized, err := browsercookies.NormalizeCookieHeaderInput(cookie)
		if err != nil {
			return validateOutcome{supported: true, message: err.Error()}
		}
		headers["cookie"] = normalized
	}

	status, body, err := validateProbeDo(ctx, http.MethodGet, deepSeekUsersCurrentURL, headers, nil)
	if err != nil {
		return validateOutcome{supported: true, message: err.Error()}
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return validateOutcome{supported: true,
			message: "userToken is invalid or expired — get a fresh one from chat.deepseek.com localStorage"}
	}
	if status != http.StatusOK {
		return validateOutcome{supported: true,
			message: "chat.deepseek.com returned HTTP " + http.StatusText(status)}
	}

	// The account-level enforcement is the answer a suspended account gets, and
	// it is not an auth failure: the credential is fine and the account is
	// punished. Reported as "invalid token" a user re-pastes a token that was
	// never the problem, so the enforcement is named for what it is.
	if enforcement := executor.DeepSeekEnforcementFromBody(body); enforcement != nil {
		return validateOutcome{supported: true,
			message: "chat.deepseek.com refused this account: " + enforcement.Message}
	}

	// This API reports an auth failure as HTTP 200 with a code in the body, so a
	// 200 alone proves nothing. Upstream's observed rejection code is 40003.
	code, msg := deepSeekEnvelopeCode(body)
	switch code {
	case deepSeekAuthFailedCode:
		return validateOutcome{supported: true,
			message: "userToken is invalid or expired — get a fresh one from chat.deepseek.com localStorage"}
	case 0:
	default:
		return validateOutcome{supported: true,
			message: "chat.deepseek.com rejected the credential: " + msg}
	}

	if !deepSeekEnvelopeHasToken(body) {
		return validateOutcome{supported: true,
			message: "chat.deepseek.com returned no access token for this userToken"}
	}
	return validateOutcome{valid: true, supported: true}
}

const deepSeekAuthFailedCode = 40003

func deepSeekEnvelope(body []byte) (code int, msg string, data jsontext.Value) {
	var envelope struct {
		Code int            `json:"code"`
		Msg  string         `json:"msg"`
		Data jsontext.Value `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return 0, "", nil
	}
	return envelope.Code, envelope.Msg, envelope.Data
}

func deepSeekEnvelopeCode(body []byte) (int, string) {
	code, msg, _ := deepSeekEnvelope(body)
	return code, msg
}

func deepSeekEnvelopeHasToken(body []byte) bool {
	_, _, data := deepSeekEnvelope(body)
	if len(data) == 0 {
		return false
	}

	var nested struct {
		BizData struct {
			Token string `json:"token"`
		} `json:"biz_data"`
	}
	if err := json.Unmarshal(data, &nested); err == nil && nested.BizData.Token != "" {
		return true
	}

	var flat struct {
		Token string `json:"token"`
	}
	return json.Unmarshal(data, &flat) == nil && flat.Token != ""
}

func validateGeminiWeb(ctx context.Context, apiKey string) validateOutcome {
	cookie := executor.GeminiWebCookieHeader(apiKey)
	if strings.TrimSpace(cookie) == "" {
		return validateOutcome{valid: true, supported: true,
			message: "No cookie configured — gemini-web still works, an anonymous session reaches one model. " +
				"Paste the cookie header of a signed-in gemini.google.com tab to reach the others."}
	}

	body, err := json.Marshal([]any{[]any{[]any{"otAQ7b", "[]", nil, "generic"}}})
	if err != nil {
		return validateOutcome{supported: true, message: "could not build the probe request: " + err.Error()}
	}
	status, response, err := validateProbeDo(ctx, http.MethodPost,
		"https://gemini.google.com/_/BardChatUi/data/batchexecute?rpcids=otAQ7b&source-path=%2Fapp&hl=en&rt=c",
		geminiWebProbeHeaders(cookie), []byte("f.req="+url.QueryEscape(string(body))))
	if err != nil {
		return validateOutcome{supported: true, message: err.Error()}
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return validateOutcome{supported: true, message: geminiWebStaleCookieAdvice}
	}
	if status != http.StatusOK {
		return validateOutcome{supported: true,
			message: "gemini.google.com returned HTTP " + http.StatusText(status)}
	}
	// The site reports a rejected session inside an HTTP-200 body, so the status
	// alone proves nothing. What distinguishes the two is the content: a usable
	// session gets a model registry back. The body is not scanned for a status
	// code, because 1016 also occurs as a constant inside a healthy registry and
	// matching on it reported every working session as a refused one.
	if !bytes.Contains(response, []byte("wrb.fr")) {
		return validateOutcome{supported: true, message: geminiWebStaleCookieAdvice}
	}
	// A registry came back, but a credential with no `__Secure-1PSIDTS` is
	// answered as a visitor's: that cookie is what carries the session to the
	// registry, and without it the session reaches one model however valid
	// the rest of the header is. Reporting that as a working credential sends
	// the user off to paste a cookie they already pasted.
	if !executor.GeminiWebHasSessionTimestamp(cookie) {
		return validateOutcome{supported: true, message: geminiWebUnsignedCookieAdvice}
	}
	return validateOutcome{valid: true, supported: true}
}

const geminiWebUnsignedCookieAdvice = "this cookie carries no __Secure-1PSIDTS, so gemini.google.com answers it " +
	"as an anonymous visitor and the session reaches one model only — copy the whole cookie header of the " +
	"signed-in tab, including __Secure-1PSIDTS"

const geminiWebStaleCookieAdvice = "gemini.google.com refused this cookie — re-copy the whole cookie header " +
	"(__Secure-1PSID, SAPISID and __Secure-1PSIDTS when present) from a signed-in gemini.google.com tab"

func geminiWebProbeHeaders(cookie string) map[string]string {
	headers := map[string]string{
		"Content-Type":  "application/x-www-form-urlencoded;charset=UTF-8",
		"Cookie":        cookie,
		"Origin":        "https://gemini.google.com",
		"Referer":       "https://gemini.google.com/app",
		"X-Same-Domain": "1",
		"User-Agent":    executor.GeminiWebUserAgent(),
	}
	if auth := executor.GeminiWebAuthorization(cookie); auth != "" {
		headers["Authorization"] = auth
	}
	return headers
}
