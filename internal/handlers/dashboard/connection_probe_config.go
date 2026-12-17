package dashboard

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"time"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy/oauth"
)

// Port of upstream src/app/api/providers/[id]/test/testUtils.js: a real probe
// for one connection (api-key/compatible and OAuth), plus status write-back.
//
// Differences from upstream, kept intentionally:
//   - Token refresh reuses the Go refresher registry (internal/proxy/oauth) and
//     the client IDs in providers.KnownOAuthConfigs, so providers upstream
//     refreshes with configs we do not carry (kimi, kimi-coding, kiro) report
//     "Token expired"/"Token invalid or revoked" instead of silently refreshing.
//   - Upstream's proactive codex "maxRefreshAgeMs" stale-window refresh is not
//     ported; the expiresAt lead window below is used for every provider, at
//     the width that provider's registry entry asks for (providers.RefreshLead)
//     rather than the flat default upstream falls back to.
const (
	// connectionProbeTimeout mirrors upstream's AbortSignal.timeout(15000).
	connectionProbeTimeout = 15 * time.Second
	// connectionProxyProbeTimeout mirrors the proxy pool test timeout.
	connectionProxyProbeTimeout = 5 * time.Second

	codexCLIVersion          = providers.CodexCLIVersion
	grokCLIProbeURL          = "https://cli-chat-proxy.grok.com/v1/user"
	grokCLIProbeUA           = providers.GrokCLIPagerUserAgent
	kimchiProbeURL           = "https://api.cast.ai/v1/llm/openai/supported-providers"
	kilocodeProbeURL         = "https://api.kilo.ai/api/profile"
	clineProbeURL            = "https://api.cline.bot/api/v1/users/me"
	googleUserinfoURL        = "https://www.googleapis.com/oauth2/v1/userinfo?alt=json"
	codexProbeURL            = "https://chatgpt.com/backend-api/codex/responses"
	cloudCodeAssistProbeURL  = "https://cloudcode-pa.googleapis.com/v1internal:loadCodeAssist"
	cloudCodeAssistProbeBody = `{"metadata":{"ideType":"IDE_UNSPECIFIED","platform":"PLATFORM_UNSPECIFIED","pluginType":"GEMINI"}}`
	// Meta's Model API lists its own catalogue for the credential that is
	// being tested, which is the same call the dashboard's live-model import
	// makes — a 401/403 is the only invalid answer. This is the Muse Code
	// subscription's connection probe as well as the pasted API key's: both
	// store the minted Model API key as the bearer token.
	museProbeURL    = "https://api.meta.ai/v1/models"
	museProbeAPIKey = "muse-spark-1.3"
	// v1m has no /models endpoint; the cheapest call that proves a key is a
	// single-token System One evaluation (upstream validateUrl defaults to
	// the provider's chat base URL).
	v1mProbeURL   = "https://v1m.ir/v1/systemone"
	v1mProbeModel = "rev-latest"
	// Nace Drex answers the same System One shape on its own host. The
	// cheapest call that proves a key is a single-token noul evaluation,
	// exactly as v1m (upstream v0.5.112, f7f6f5e).
	naceProbeURL   = "https://console.nace.ai/v1/systemone"
	naceProbeModel = "drex-max"
	// MiniMax Code publishes its model catalogue on the agent gateway (the
	// same endpoint the dashboard imports from), so a connection probe is a
	// plain bearer call there: a 401/403 is the only invalid answer.
	miniMaxCodeCatalogURL       = "https://agent.minimax.cn/mavis/api/v1/models?region=cn&buildEnv=prod"
	miniMaxCodeGlobalCatalogURL = "https://agent.minimax.io/mavis/api/v1/models?region=en&buildEnv=prod"
	// OpenCode Console member endpoint (upstream decolua/9router 3fd1242,
	// src/app/api/providers/[id]/test/testUtils.js OAUTH_TEST_CONFIG): the
	// Console device-grant bearer proves the sign-in is live without
	// spending inference quota, which is exactly what the CLI's own account
	// check does. Go and Zen share one Console account.
	opencodeConsoleUserURL = "https://opencode.ai/console/api/user"
	opencodeConsoleProbeUA = "opencode/1.18.31"
)

// AnthropicValidationModel is the model an Anthropic-compatible endpoint is
// probed with when the connection names none itself — no defaultModel and no
// providerSpecificData.assignedModel — for both the dashboard connection test
// and provider-node validation. Upstream hardcoded "claude-3-haiku-20240307",
// which Anthropic has since retired, so probing a valid API key against it
// now fails. The id is the one the model registry and pricing tables already
// carry ("claude-haiku-4-5-20251001"), so a probe never names a model the rest
// of the app does not know.
const AnthropicValidationModel = "claude-haiku-4-5-20251001"

// connectionProbeData is the connection blob the probe reads, mirroring the
// fields upstream's testUtils.js touches.
type connectionProbeData struct {
	APIKey                 string         `json:"apiKey"`
	AccessToken            string         `json:"accessToken"`
	RefreshToken           string         `json:"refreshToken"`
	ExpiresAt              string         `json:"expiresAt"`
	DefaultModel           string         `json:"defaultModel"`
	ProviderSpecificData   map[string]any `json:"providerSpecificData"`
	ConnectionProxyEnabled bool           `json:"connectionProxyEnabled"`
	ConnectionProxyURL     string         `json:"connectionProxyUrl"`
	ConnectionNoProxy      string         `json:"connectionNoProxy"`
	AllowPrivateNetworking bool           `json:"allowPrivateNetworking"`
}

// probeOutcome is one connection-test result. valid=false + message mirrors
// upstream's {valid, error}; tokens is set when a refresh happened.
type probeOutcome struct {
	valid     bool
	message   string
	refreshed bool
	tokens    *oauth.TokenResult
	appealURL string // Google appeal link for a TOS-banned Antigravity account
}

// connectionProbeDo performs the outbound request of a connection test.
// Package-level so tests can stub the network, mirroring validateProbeDo.
var connectionProbeDo = func(ctx context.Context, client *http.Client, method, rawURL string, headers map[string]string, body []byte) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, connectionProbeTimeout)
	defer cancel()

	// Same identity rule as validateProbeDo: an unset User-Agent would go out
	// as the Go default and be refused by an edge WAF (Nous Research's
	// Cloudflare answers the probe's own /v1/chat/completions with 403).
	headers = handlerutil.WithDefaultUserAgent(headers)

	var reader io.Reader
	if len(body) > 0 {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return 0, nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if isProxyFailure(err, resp) {
		if resp != nil {
			_ = resp.Body.Close()
		}
		var directReader io.Reader
		if len(body) > 0 {
			directReader = bytes.NewReader(body)
		}
		if directReq, dErr := http.NewRequestWithContext(ctx, method, rawURL, directReader); dErr == nil {
			for k, v := range headers {
				directReq.Header.Set(k, v)
			}
			if directResp, dErr2 := directProbeClient.Do(directReq); dErr2 == nil {
				resp = directResp
				err = nil
			}
		}
	}
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, out, err
}

// oauthProbeConfig mirrors OAUTH_TEST_CONFIG in upstream testUtils.js.
type oauthProbeConfig struct {
	url             string
	buildURL        func(token string) string
	method          string
	authHeader      string
	authPrefix      string
	extraHeaders    map[string]string
	body            string
	acceptStatuses  []int
	softFailMessage map[int]string
	checkExpiry     bool
	refreshable     bool
	tokenExists     bool
	noAuth          bool
}

// oauthProbeConfigs is the per-provider OAuth probe matrix.
var oauthProbeConfigs = map[string]oauthProbeConfig{
	"claude": {checkExpiry: true, refreshable: true},
	"codex": {
		url:            codexProbeURL,
		method:         http.MethodPost,
		authHeader:     "Authorization",
		authPrefix:     "Bearer ",
		extraHeaders:   map[string]string{"Content-Type": "application/json", "originator": "codex_cli_rs", "User-Agent": codexProbeUA(), "version": providers.LiveCodexCLIVersion()},
		body:           `{"model":"gpt-5.3-codex","input":[],"stream":false,"store":false}`,
		acceptStatuses: []int{http.StatusBadRequest},
		refreshable:    true,
	},
	"gemini-cli": {
		url: googleUserinfoURL, method: http.MethodGet,
		authHeader: "Authorization", authPrefix: "Bearer ", refreshable: true,
	},
	"agy": {
		url: googleUserinfoURL, method: http.MethodGet,
		authHeader: "Authorization", authPrefix: "Bearer ", refreshable: true,
	},
	"antigravity": {
		url: googleUserinfoURL, method: http.MethodGet,
		authHeader: "Authorization", authPrefix: "Bearer ", refreshable: true,
	},
	"github": {
		url: "https://api.github.com/user", method: http.MethodGet,
		authHeader: "Authorization", authPrefix: "Bearer ",
		extraHeaders: map[string]string{"User-Agent": "9Router", "Accept": "application/vnd.github+json"},
	},
	"iflow": {
		buildURL: func(token string) string {
			return "https://iflow.cn/api/oauth/getUserInfo?accessToken=" + url.QueryEscape(token)
		},
		method: http.MethodGet, noAuth: true,
	},
	"kiro":        {checkExpiry: true, refreshable: true},
	"qoder":       {url: "https://openapi.qoder.sh/api/v1/userinfo", method: http.MethodGet, authHeader: "Authorization", authPrefix: "Bearer "},
	"qoder-cn":    {url: "https://openapi.qoder.com.cn/api/v1/userinfo", method: http.MethodGet, authHeader: "Authorization", authPrefix: "Bearer "},
	"qoder-team":  {url: "https://openapi.qoder.com.cn/api/v1/userinfo", method: http.MethodGet, authHeader: "Authorization", authPrefix: "Bearer "},
	"kimi":        {checkExpiry: true, refreshable: true},
	"kimi-coding": {checkExpiry: true, refreshable: true},
	// MiniMax Code publishes its own catalogue on the agent gateway, so the
	// probe proves the credential the same way the quota read does — and the
	// token is refreshable, unlike the API-key MiniMax providers.
	"minimax-code":        {url: miniMaxCodeCatalogURL, method: http.MethodGet, authHeader: "Authorization", authPrefix: "Bearer ", checkExpiry: true, refreshable: true},
	"minimax-code-global": {url: miniMaxCodeGlobalCatalogURL, method: http.MethodGet, authHeader: "Authorization", authPrefix: "Bearer ", checkExpiry: true, refreshable: true},
	// A Muse Code subscription stores the minted Model API key as its bearer
	// token, so the catalogue call proves the credential exactly the same way
	// it does for a pasted dev.meta.ai key — and there is nothing to refresh,
	// which is why refreshable stays off.
	"muse": {
		url: museProbeURL, method: http.MethodGet,
		authHeader: "Authorization", authPrefix: "Bearer ",
		extraHeaders: map[string]string{
			"Accept":        "application/json",
			"x-api-version": "1.0.0",
		},
	},
	// OpenCode Go / Zen share one Console device grant (upstream decolua/9router
	// 3fd1242): the Console member endpoint proves the device-grant token is
	// live the way the CLI's own account check does, and a rejected bearer
	// renews through the shared refresher before the connection is called
	// invalid.
	"opencode-go": {
		url: opencodeConsoleUserURL, method: http.MethodGet,
		authHeader: "Authorization", authPrefix: "Bearer ",
		extraHeaders: map[string]string{
			"Accept":     "application/json",
			"User-Agent": opencodeConsoleProbeUA,
		},
		refreshable: true,
	},
	"opencode-zen": {
		url: opencodeConsoleUserURL, method: http.MethodGet,
		authHeader: "Authorization", authPrefix: "Bearer ",
		extraHeaders: map[string]string{
			"Accept":     "application/json",
			"User-Agent": opencodeConsoleProbeUA,
		},
		refreshable: true,
	},
	"nous": {
		url:          providers.NousChatCompletionsURL,
		method:       http.MethodPost,
		authHeader:   "Authorization",
		authPrefix:   "Bearer ",
		extraHeaders: map[string]string{"Content-Type": "application/json"},
		body:         `{"model":"` + providers.NousValidationModel + `","messages":[{"role":"user","content":"` + probeMessageContent + `"}],"max_tokens":1,"stream":false}`,
		refreshable:  true,
	},
	"cursor":         {tokenExists: true},
	"kilocode":       {url: kilocodeProbeURL, method: http.MethodGet, authHeader: "Authorization", authPrefix: "Bearer "},
	"cline":          {refreshable: true},
	"clinepass":      {refreshable: true},
	"freebuff":       {},
	"gitlab":         {url: "https://gitlab.com/api/v4/user", method: http.MethodGet, authHeader: "Authorization", authPrefix: "Bearer "},
	"codebuddy-cn":   {tokenExists: true},
	"codebuddy-intl": {tokenExists: true},
	// The stored credential only authorizes the account API; model access
	// needs a minted LLM token, so the test walks both layers (probeZed).
	"windsurf":  {tokenExists: true},
	"trae":      {tokenExists: true},
	"devin":     {tokenExists: true},
	"devin-cli": {tokenExists: true},
	"agy-acp":   {tokenExists: true},
	// opencode-acp drives the local OpenCode CLI: the credential is the
	// CLI's own signed-in session, not a token on the connection.
	"opencode-acp": {tokenExists: true},
	"kimchi": {
		url: kimchiProbeURL, method: http.MethodGet,
		authHeader: "Authorization", authPrefix: "Bearer ",
		extraHeaders: map[string]string{"Accept": "application/json", "User-Agent": "kimchi/0.1.40"},
	},
	"grok-cli": {
		url: grokCLIProbeURL, method: http.MethodGet,
		authHeader: "Authorization", authPrefix: "Bearer ",
		extraHeaders: map[string]string{
			"Accept":                   "application/json",
			"User-Agent":               grokCLIProbeUA,
			"x-xai-token-auth":         "xai-grok-cli",
			"x-grok-client-identifier": providers.GrokCLIPagerIdentifier,
			"x-grok-client-version":    providers.GrokCLIVersion,
		},
		refreshable:    true,
		acceptStatuses: []int{http.StatusPaymentRequired},
		softFailMessage: map[int]string{
			http.StatusPaymentRequired: "Connected, but Grok Build credits are exhausted (spending limit). Add credits or upgrade SuperGrok.",
		},
	},
	"xai": {
		url: grokCLIProbeURL, method: http.MethodGet,
		authHeader: "Authorization", authPrefix: "Bearer ",
		extraHeaders: map[string]string{
			"Accept":                   "application/json",
			"User-Agent":               grokCLIProbeUA,
			"x-xai-token-auth":         "xai-grok-cli",
			"x-grok-client-identifier": providers.GrokCLIPagerIdentifier,
			"x-grok-client-version":    providers.GrokCLIVersion,
		},
		refreshable:    true,
		acceptStatuses: []int{http.StatusPaymentRequired},
		softFailMessage: map[int]string{
			http.StatusPaymentRequired: "Connected, but Grok Build credits are exhausted (spending limit). Add credits or upgrade SuperGrok.",
		},
	},
}

func codexProbeUA() string { ua, _ := providers.CodexIdentityHeaders(); return ua }
