package dashboard

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"strings"

	"9router/proxy/internal/proxy/executor"
)

func validateQoder(ctx context.Context, provider, apiKey string, psd map[string]any) validateOutcome {
	ep := executor.QoderEndpointsFor(provider)
	token := strings.TrimSpace(apiKey)
	if token == "" {
		token = psdStr(psd, "accessToken")
	}
	if token == "" {
		return validateOutcome{supported: true, message: "Qoder credential is empty"}
	}
	userID := psdStr(psd, "userId", "user_id", "id")

	do := qoderProbeDoer(ctx)
	if executor.IsQoderPAT(token) {
		// A PAT cannot sign COSY requests — exchange it for a job token first.
		jobToken, err := executor.ExchangeQoderJobToken(ctx, do, ep.JobTokenExchangeURL, token)
		if err != nil {
			return validateOutcome{supported: true, message: err.Error()}
		}
		token = jobToken
		if userID == "" {
			userID = executor.FetchQoderUserID(ctx, do, ep.UserInfoURL, jobToken)
		}
	}
	if userID == "" {
		// COSY signing needs a user id; without it the model list cannot be asked for.
		return validateOutcome{supported: true, message: "Qoder user ID missing — re-login or paste a PAT"}
	}

	modelListURL := ep.ModelListURLForToken(token)
	headers, err := executor.BuildQoderCosyHeaders(nil, modelListURL, executor.QoderCosyCreds{
		UserID:    userID,
		AuthToken: token,
		MachineID: psdStr(psd, "machineId", "machine_id"),
	})
	if err != nil {
		return validateOutcome{supported: true, message: err.Error()}
	}
	headers["Accept"] = "application/json"
	headers["Accept-Encoding"] = "identity"

	status, body, err := do(ctx, http.MethodGet, modelListURL, headers, nil)
	if err != nil {
		return validateOutcome{supported: true, message: err.Error()}
	}
	if status < 200 || status >= 300 {
		return validateOutcome{supported: true, message: fmt.Sprintf("Qoder model list returned %d", status)}
	}
	if countQoderCatalogModels(body) == 0 {
		return validateOutcome{supported: true, message: "Qoder returned no models for this credential"}
	}
	return validateOutcome{valid: true, supported: true}
}

// qoderProbeDoer adapts the dashboard's probe seam to the Qoder transport
// interface, so chat and the dashboard share one implementation of the
// credential exchange and the model-list fetch while keeping their own
// transports (the probe honours a connection's proxy-bound client and is
// stubbed in tests).
func qoderProbeDoer(ctx context.Context) executor.QoderDoer {
	return func(innerCtx context.Context, method, rawURL string, headers map[string]string, body []byte) (int, []byte, error) {
		return validateProbeDo(innerCtx, method, rawURL, headers, body)
	}
}

// countQoderCatalogModels counts the routable entries of a /algo/api/v2/model/list
// answer ({chat:[{key, enable}]}), mirroring upstream's models.length filter.
func countQoderCatalogModels(body []byte) int {
	var out struct {
		Chat []map[string]any `json:"chat"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return 0
	}
	count := 0
	for _, entry := range out.Chat {
		key, _ := entry["key"].(string)
		if key == "" {
			continue
		}
		if enable, ok := entry["enable"].(bool); ok && !enable {
			continue
		}
		count++
	}
	return count
}
