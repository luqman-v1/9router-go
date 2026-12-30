package dashboard

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"sort"
	"strings"

	"9router/proxy/internal/providers"
)

// CopilotModel is one catalogue entry as the dashboard renders it.
type CopilotModel struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	IsReasoning bool   `json:"isReasoning,omitempty"`
}

func isGitHubProvider(providerID string) bool {
	return providerID == "github"
}

type copilotCatalogItem struct {
	ID                 string `json:"id"`
	Name               string `json:"name"`
	Model              string `json:"model"`
	SupportedEndpoints []struct {
		Endpoint string `json:"endpoint"`
	} `json:"supported_endpoints"`
	Capabilities struct {
		Type     string `json:"type"`
		Family   string `json:"family"`
		Limits   any    `json:"limits"`
		Supports struct {
			Reasoning any `json:"reasoning"`
		} `json:"supports"`
	} `json:"capabilities"`
	Policy struct {
		State string `json:"state"`
	} `json:"policy"`
}

func isRoutableCopilotChatModel(item copilotCatalogItem) bool {
	id := strings.TrimSpace(item.ID)
	if id == "" {
		id = strings.TrimSpace(item.Model)
	}
	if id == "" {
		return false
	}
	// policy.state is authoritative.
	if state := strings.ToLower(strings.TrimSpace(item.Policy.State)); state != "" && state != "enabled" {
		return false
	}
	kind := strings.ToLower(strings.TrimSpace(item.Capabilities.Type))
	if kind != "" {
		return kind == "chat"
	}
	// No capability block: fall back to a chat-shaped endpoint list.
	for _, ep := range item.SupportedEndpoints {
		if strings.Contains(strings.ToLower(ep.Endpoint), "chat") {
			return true
		}
	}
	return false
}

func copilotModelID(item copilotCatalogItem) string {
	if id := strings.TrimSpace(item.ID); id != "" {
		return id
	}
	return strings.TrimSpace(item.Model)
}

func copilotTokenFromData(data string) string {
	if strings.TrimSpace(data) == "" {
		return ""
	}
	var conn struct {
		AccessToken          string `json:"accessToken"`
		APIKey               string `json:"apiKey"`
		ProviderSpecificData struct {
			CopilotToken string `json:"copilotToken"`
		} `json:"providerSpecificData"`
	}
	if err := json.Unmarshal([]byte(data), &conn); err != nil {
		return ""
	}
	if t := strings.TrimSpace(conn.ProviderSpecificData.CopilotToken); t != "" {
		return t
	}
	if t := strings.TrimSpace(conn.AccessToken); t != "" {
		return t
	}
	return strings.TrimSpace(conn.APIKey)
}

func parseCopilotCatalog(raw []byte) []CopilotModel {
	if len(raw) == 0 {
		return nil
	}
	var items []copilotCatalogItem
	if err := json.Unmarshal(raw, &items); err != nil {
		var env struct {
			Data []copilotCatalogItem `json:"data"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			return nil
		}
		items = env.Data
	}
	out := make([]CopilotModel, 0, len(items))
	for _, item := range items {
		if !isRoutableCopilotChatModel(item) {
			continue
		}
		name := strings.TrimSpace(item.Name)
		if name == "" {
			name = copilotModelID(item)
		}
		out = append(out, CopilotModel{
			ID:          copilotModelID(item),
			Name:        name,
			IsReasoning: item.Capabilities.Family != "",
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func fetchCopilotCatalogModels(ctx context.Context, data string) ([]CopilotModel, error) {
	token := copilotTokenFromData(data)
	if token == "" {
		return nil, errCopilotNoCredential
	}
	headers := providers.GitHubCopilotChatHeaders("application/json", "user")
	headers["Authorization"] = "Bearer " + token

	status, body, err := validateProbeDo(ctx, http.MethodGet, "https://api.githubcopilot.com/models", headers, nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, &upstreamStatusError{Status: status, Body: strings.TrimSpace(string(body))}
	}
	return parseCopilotCatalog(body), nil
}

var errCopilotNoCredential = &upstreamStatusError{Status: http.StatusUnauthorized, Body: "no Copilot credential found"}

// upstreamStatusError carries an upstream status and body so callers can map it
// onto the same status the dashboard reports for every other provider.
type upstreamStatusError struct {
	Status int
	Body   string
}

func (e *upstreamStatusError) Error() string {
	if e.Body == "" {
		return "upstream returned " + http.StatusText(e.Status)
	}
	return e.Body
}
