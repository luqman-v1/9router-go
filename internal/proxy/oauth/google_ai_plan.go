package oauth

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"9router/proxy/internal/providers"
)

// Google AI Ultra plan token refresh (upstream decolua/9router a8dada61,
// open-sse/services/googleAiPlanAuth.js refreshGoogleAiPlanToken).
//
// The grant is DPoP-bound: Google ties the refresh token to the P-256 key the
// sign-in minted, so every redeem carries a proof signed by that key, stored
// in the connection's providerSpecificData.dpopJwk. Two single retries exist
// because both refusals are the endpoint asking for one more piece:
//   - use_dpop_nonce: the endpoint issued a nonce in the dpop-nonce response
//     header that the next proof must carry;
//   - invalid_dpop_proof with a Date header: the proof's iat disagreed with
//     Google's clock, so the offset is learned and the proof re-stamped.
// A refresh token is spent by a refused redeem, so neither retry is a loop:
// one attempt each, then the failure stands.

const (
	// googleAiPlanRefreshTimeout mirrors upstream's 30s token request budget.
	googleAiPlanRefreshTimeout = 30 * time.Second
	// googleAiPlanNonceField is the last dpop-nonce the endpoint issued.
	googleAiPlanNonceField = "dpopNonce"
)

// googleAiPlanTokenURL is Google's token endpoint. A var so a test can point
// the refresher at a fake upstream, the way the other refreshers do.
var googleAiPlanTokenURL = "https://oauth2.googleapis.com/token"

// GoogleAiPlanTokenURLEnv is the env override that points the DPoP-bound
// token exchange and refresh at another endpoint. The exchange's proof binds
// to the endpoint's origin and path, so a test that moves the endpoint moves
// the proof with it — one hook covers both callers.
const GoogleAiPlanTokenURLEnv = "GOOGLE_AI_PLAN_TOKEN_URL"

// GoogleAiPlanTokenEndpoint resolves the token endpoint the sign-in handler
// and the refresher both POST to.
func GoogleAiPlanTokenEndpoint() string {
	if v := strings.TrimSpace(os.Getenv(GoogleAiPlanTokenURLEnv)); v != "" {
		return v
	}
	return googleAiPlanTokenURL
}

// googleAiPlanDeadGrantCodes are the refusals that end the grant: only a new
// sign-in fixes them, so the row parks instead of retrying forever.
var googleAiPlanDeadGrantCodes = map[string]bool{
	"invalid_grant": true,
}

func init() {
	Register("google-ai-plan", refreshGoogleAiPlan)
}

// googleAiPlanTokenAnswer is one token-endpoint response, normalized.
type googleAiPlanTokenAnswer struct {
	Status       int
	AccessToken  string
	RefreshToken string
	ExpiresIn    int
	Scope        string
	Error        string
	ErrorDesc    string
	Nonce        string
	ServerTimeS  int64
}

// refreshGoogleAiPlan redeems a refresh token with the grant's DPoP key.
func refreshGoogleAiPlan(ctx context.Context, p *Params) (*TokenResult, error) {
	if p.RefreshToken == "" {
		return nil, fmt.Errorf("google-ai-plan: refresh_token is required")
	}
	psd := p.ProviderSpecificData
	key, ok := DPoPKeyFromPSD(psd)
	if !ok {
		// Without the bound key every redeem is refused, and a refused
		// redeem spends the refresh token. Report it as the unrecoverable
		// shape the repo already treats as terminal (upstream returns
		// {error: "unrecoverable_refresh_error"} here) so the row parks for
		// a re-login instead of burning the grant.
		return nil, &providers.OAuthRefreshError{
			Status: http.StatusBadRequest,
			Body:   "google-ai-plan: connection has no DPoP key (unrecoverable_refresh_error), sign in again",
		}
	}

	client := p.Client
	if client == nil {
		client = &http.Client{Timeout: googleAiPlanRefreshTimeout}
	}

	clientID, clientSecret := googleAiPlanClientConfig()
	tokenURL := GoogleAiPlanTokenEndpoint()
	nonce := strings.TrimSpace(psd[googleAiPlanNonceField])
	nonceRetried, clockRetried := false, false
	for {
		jti := randomDPoPJTI()
		proof, err := key.Proof(tokenURL, jti, dpopNowS(), nonce)
		if err != nil {
			return nil, fmt.Errorf("google-ai-plan: sign dpop proof: %w", err)
		}
		answer := googleAiPlanPostToken(ctx, client, tokenURL, clientID, clientSecret, url.Values{
			"grant_type":    {"refresh_token"},
			"refresh_token": {p.RefreshToken},
		}, proof)

		if answer.Status == http.StatusOK && answer.AccessToken != "" && answer.ExpiresIn > 0 {
			// The bound key is written back unchanged: it identifies the
			// grant, so a refresh must never rotate it. Only the endpoint's
			// nonce is updated, for the next redeem.
			kept := make(map[string]any, len(psd)+1)
			for k, v := range psd {
				kept[k] = v
			}
			if answer.Nonce != "" {
				kept[googleAiPlanNonceField] = answer.Nonce
			}
			// Google rotates the grant on some redeems; the answer's token
			// wins and the stored one is carried forward otherwise.
			refreshToken := answer.RefreshToken
			if refreshToken == "" {
				refreshToken = p.RefreshToken
			}
			return &TokenResult{
				AccessToken:          answer.AccessToken,
				RefreshToken:         refreshToken,
				ExpiresIn:            answer.ExpiresIn,
				Scope:                answer.Scope,
				ProviderSpecificData: kept,
			}, nil
		}

		switch {
		case answer.Status == http.StatusBadRequest && answer.Error == "use_dpop_nonce" &&
			answer.Nonce != "" && answer.Nonce != nonce && !nonceRetried:
			nonceRetried, nonce = true, answer.Nonce
			continue
		case answer.Status == http.StatusBadRequest && answer.Error == "invalid_dpop_proof" &&
			answer.ServerTimeS > 0 && !clockRetried:
			clockRetried = true
			learnClockOffset(answer.ServerTimeS)
			continue
		case googleAiPlanDeadGrantCodes[answer.Error]:
			return nil, &providers.OAuthRefreshError{
				Status: answer.Status,
				Body:   "google-ai-plan: grant ended (" + answer.Error + "), sign in again",
			}
		}
		return nil, &providers.OAuthRefreshError{
			Status: answer.Status,
			Body:   googleAiPlanRefreshErrorBody(answer),
		}
	}
}

// googleAiPlanClientConfig carries the public client credentials. The secret
// rides an env var the way the other Google clients do (see
// providers.KnownOAuthConfigs); the fork never commits one in source.
func googleAiPlanClientConfig() (clientID, clientSecret string) {
	cfg := providers.KnownOAuthConfigs["google-ai-plan"]
	return cfg.ClientID, cfg.ClientSecret
}

// googleAiPlanPostToken POSTs one form-encoded token request carrying the DPoP
// proof header, and normalizes the answer.
func googleAiPlanPostToken(
	ctx context.Context, client *http.Client, tokenURL string,
	clientID, clientSecret string, form url.Values, proof string,
) googleAiPlanTokenAnswer {
	form.Set("client_id", clientID)
	if clientSecret != "" {
		form.Set("client_secret", clientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return googleAiPlanTokenAnswer{Status: http.StatusBadGateway, Error: "request_build", ErrorDesc: err.Error()}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("DPoP", proof)

	resp, err := client.Do(req)
	if err != nil {
		return googleAiPlanTokenAnswer{Status: http.StatusBadGateway, Error: "transport", ErrorDesc: err.Error()}
	}
	defer func() { _ = resp.Body.Close() }()

	var wire struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
		Scope        string `json:"scope"`
		Error        string `json:"error"`
		Description  string `json:"error_description"`
	}
	// Cap the read so a token endpoint echoing the request cannot flood the
	// refresher; the body is never logged verbatim.
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxRefreshBodyBytes))
	_ = json.Unmarshal(raw, &wire)

	answer := googleAiPlanTokenAnswer{
		Status:       resp.StatusCode,
		AccessToken:  wire.AccessToken,
		RefreshToken: wire.RefreshToken,
		ExpiresIn:    wire.ExpiresIn,
		Scope:        wire.Scope,
		Error:        wire.Error,
		ErrorDesc:    wire.Description,
		Nonce:        strings.TrimSpace(resp.Header.Get("dpop-nonce")),
	}
	// A proof refused for skew names the server clock in the Date header;
	// learning from it is what makes the single retry succeed.
	if serverTime, err := http.ParseTime(resp.Header.Get("Date")); err == nil {
		answer.ServerTimeS = serverTime.Unix()
	}
	return answer
}

// googleAiPlanRefreshErrorBody shapes a refused redeem for the rotation
// cooldown, carrying the endpoint's own description when it gave one.
func googleAiPlanRefreshErrorBody(answer googleAiPlanTokenAnswer) string {
	detail := answer.ErrorDesc
	if detail == "" {
		detail = answer.Error
	}
	if detail == "" {
		return fmt.Sprintf("google-ai-plan: token endpoint returned %s", strconv.Itoa(answer.Status))
	}
	return "google-ai-plan: token endpoint returned " + strconv.Itoa(answer.Status) + ": " + detail
}
