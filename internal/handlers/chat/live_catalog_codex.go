package chat

// Live catalogue resolution for the Codex (ChatGPT OAuth) provider.
//
// The Codex CLI lists the models an account may run at
// GET https://chatgpt.com/backend-api/codex/models?client_version=<cli>, behind
// the account's OAuth access token and the codex_cli_rs identity headers
// (upstream decolua/9router src/app/api/providers/[id]/models/route.js). Without
// this resolver a Codex model released after the last gateway build is missing
// from /v1/models and the dashboard picker until a new release ships the static
// registry entry (#2255).
//
// The feed states each model's context_window, max_context_window and
// supported_reasoning_levels, so the listing publishes the provider's own
// numbers instead of the static table's family guess. Entries the backend marks
// visibility "hide" are still routable and stay in the catalog: gpt-reserve and
// codex-auto-review are hidden there yet the registry has always served them.

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"

	json "encoding/json/v2"

	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

// codexCatalogURL is the Codex CLI model list. The host part is a variable so
// tests can point the resolver at a local server; client_version is appended
// per request because the backend rejects a request without it.
var codexCatalogURL = "https://chatgpt.com/backend-api/codex/models"

// codexLiveReviewSuffix mirrors providers' synthesized review lane. It is
// repeated here because the providers constant is unexported.
const codexLiveReviewSuffix = "-review"

// fetchCodexLiveCatalog returns the models the Codex backend lists for this
// account, with the windows and reasoning levels it declares for each.
func (h *ChatHandler) fetchCodexLiveCatalog(ctx context.Context, conn *models.ProviderConnection, connData *shared.ConnectionData, accessToken string) []LiveModel {
	reqCtx, cancel := context.WithTimeout(ctx, liveCatalogFastHTTP)
	defer cancel()

	// Model discovery must identify as the same Codex CLI version as
	// inference (upstream: client_version=${codexProvider.transport.cliVersion}).
	endpoint, err := url.Parse(codexCatalogURL)
	if err != nil {
		return nil
	}
	query := endpoint.Query()
	query.Set("client_version", providers.LiveCodexCLIVersion())
	endpoint.RawQuery = query.Encode()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+accessToken)
	// Upstream sends originator alone; the CLI identity pair keeps the
	// endpoint behaving like the client it was built for.
	req.Header.Set("originator", "codex_cli_rs")
	if ua, ver := providers.CodexIdentityHeaders(); ua != "" {
		req.Header.Set("User-Agent", ua)
		req.Header.Set("version", ver)
	}

	resp, err := h.Client.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		if resp != nil {
			_ = resp.Body.Close()
			noteAuthFailure(conn.ID, resp.StatusCode)
		}
		if err != nil {
			log.Warn("models", "codex catalog fetch failed", "conn", conn.ID, "error", err)
		}
		return nil
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil
	}
	return parseCodexLiveModels(body)
}

// codexFeedModel is the subset of one backend-api/codex/models entry the
// gateway publishes. The payload carries far more (instructions, tool schemas,
// truncation policy); only the facts /v1/models and the combo seat walk read
// are decoded here.
type codexFeedModel struct {
	Slug                     string   `json:"slug"`
	DisplayName              string   `json:"display_name"`
	Type                     string   `json:"type"`
	ContextWindow            int      `json:"context_window"`
	MaxContextWindow         int      `json:"max_context_window"`
	DefaultReasoningLevel    string   `json:"default_reasoning_level"`
	InputModalities          []string `json:"input_modalities"`
	SupportedReasoningLevels []struct {
		Effort string `json:"effort"`
	} `json:"supported_reasoning_levels"`
}

// parseCodexLiveModels reads the models array of the Codex feed.
//
// Two variants are synthesized around each entry, matching the upstream
// catalog transformation: `<id>[1m]` when max_context_window exceeds
// context_window (every GPT-6 entry today: 272k vs 872k), and `<id>-review`
// for every chat model. Both ids exist in the registry, and the backend
// serves them through the same upstream model id.
func parseCodexLiveModels(body []byte) []LiveModel {
	var payload struct {
		Models []codexFeedModel `json:"models"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return nil
	}

	seen := make(map[string]bool, len(payload.Models)*3)
	out := make([]LiveModel, 0, len(payload.Models)*3)
	appendEntry := func(id, name string, ctxLen int, thinking, vision bool, levels []string, defaultLevel string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, LiveModel{
			ID:            id,
			Name:          name,
			ContextLength: ctxLen,
			Capabilities: &LiveCapabilities{
				Thinking:        thinking,
				Agentic:         true,
				Vision:          vision,
				ContextWindow:   ctxLen,
				ThinkingLevels:  levels,
				ThinkingDefault: defaultLevel,
			},
			// max_output_tokens is null in the feed, so only the window is the
			// backend's own number.
			LimitsAuthoritative: ctxLen > 0,
		})
	}
	for _, entry := range payload.Models {
		id := strings.TrimSpace(entry.Slug)
		if id == "" {
			continue
		}

		levels := make([]string, 0, len(entry.SupportedReasoningLevels))
		for _, level := range entry.SupportedReasoningLevels {
			if effort := strings.TrimSpace(level.Effort); effort != "" {
				levels = append(levels, effort)
			}
		}
		vision := false
		for _, modality := range entry.InputModalities {
			if strings.EqualFold(modality, "image") {
				vision = true
				break
			}
		}
		name := entry.DisplayName
		if name == "" {
			name = id
		}
		thinking := len(levels) > 0

		appendEntry(id, name, entry.ContextWindow, thinking, vision, levels, entry.DefaultReasoningLevel)
		// The variants route to the base id: CodexUpstreamModelID strips both
		// suffixes before forwarding, so the catalog id is what the picker
		// shows while the backend still sees `id`.
		if entry.MaxContextWindow > entry.ContextWindow {
			appendEntry(id+"[1m]", name+" (extended context)", entry.MaxContextWindow, thinking, vision, levels, entry.DefaultReasoningLevel)
		}
		// The review lane exists for chat models only; an entry that already
		// is a review (codex-auto-review) gets no second suffix.
		if entry.Type != "image" && !strings.Contains(id, "embed") && !strings.HasSuffix(id, codexLiveReviewSuffix) {
			appendEntry(id+codexLiveReviewSuffix, name+" Review", entry.ContextWindow, thinking, vision, levels, entry.DefaultReasoningLevel)
		}
	}
	return out
}
