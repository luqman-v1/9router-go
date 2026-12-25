package dashboard

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/updater"
)

var (
	clineModelsURL            = "https://api.cline.bot/api/v1/ai/cline/models"
	clineRecommendedModelsURL = "https://api.cline.bot/api/v1/ai/cline/recommended-models"
)

type clineModelItem struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

const clineCatalogTimeout = 15 * time.Second

const clinePassModelPrefix = "cline-pass/"

var clineStaticFallbackModels = []string{
	"cline-free/deepseek-v4.1-flash",
	"cline-free/muse-spark-1.3-contributor",
	"stealth/union-alpha",
	"z-ai/glm-5.3-flash",
	"openai/gpt-6-astra",
	"moonshotai/kimi-k3",
	"anthropic/claude-opus-5",
	"x-ai/grok-4.5",
	"deepseek/deepseek-v4-flash",
	"google/gemini-3.1-pro-preview",
}

var clineExtraCatalogRows = []string{
	"cline-free/deepseek-v4.1-flash",
	"cline-free/muse-spark-1.3-contributor",
	"google/pixel-canary",
	"openrouter/pixel-canary",
}

func isClineProvider(providerID string) bool {
	switch strings.ToLower(strings.TrimSpace(providerID)) {
	case "cline", "cl":
		return true
	default:
		return false
	}
}

func isClinePassProvider(providerID string) bool {
	switch strings.ToLower(strings.TrimSpace(providerID)) {
	case "clinepass", "cline-pass", "cp":
		return true
	default:
		return false
	}
}

func isClineFamily(providerID string) bool {
	return isClineProvider(providerID) || isClinePassProvider(providerID)
}

func clineCanonical(providerID string) string {
	if isClinePassProvider(providerID) {
		return "clinepass"
	}
	return "cline"
}

func fetchClineModels(ctx context.Context, providerID, data string, timeout time.Duration) ([]clineModelItem, string, error) {
	canonical := clineCanonical(providerID)
	isPass := canonical == "clinepass"

	token := clineTokenFromData(data)
	if token == "" {
		return clineFallbackModels(isPass), "No Cline credential on this connection — using the built-in fallback catalogue.", nil
	}
	raw, status, err := getClineCatalog(ctx, clineEndpointFor(isPass), token, timeout)
	if err != nil {
		return clineFallbackModels(isPass), "Live Cline catalogue unreachable (" + err.Error() + ") — using the built-in fallback catalogue.", nil
	}
	if status != http.StatusOK {
		return clineFallbackModels(isPass), "Cline catalogue returned HTTP " + strconv.Itoa(status) + " — using the built-in fallback catalogue.", nil
	}
	items := parseClineCatalog(raw, isPass)
	if len(items) == 0 {
		return clineFallbackModels(isPass), "Cline catalogue contained no usable chat models — using the built-in fallback catalogue.", nil
	}
	items = mergeClineExtraCatalogRows(items, isPass)
	sortClineModels(items)
	return items, "", nil
}

func clineTokenFromData(data string) string {
	var parsed struct {
		AccessToken string `json:"accessToken"`
		APIKey      string `json:"apiKey"`
	}
	if err := json.Unmarshal([]byte(data), &parsed); err != nil {
		return ""
	}
	return strings.TrimSpace(firstNonEmpty(parsed.AccessToken, parsed.APIKey))
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func mergeClineExtraCatalogRows(items []clineModelItem, isPass bool) []clineModelItem {
	if isPass {
		return items
	}
	have := make(map[string]bool, len(items))
	for _, m := range items {
		have[m.ID] = true
	}
	for _, id := range clineExtraCatalogRows {
		if have[id] {
			continue
		}
		items = append(items, clineModelItem{ID: id, Name: id})
		have[id] = true
	}
	return items
}

func clineEndpointFor(isPass bool) string {
	if isPass {
		return clineRecommendedModelsURL
	}
	return clineModelsURL
}

func getClineCatalog(ctx context.Context, url, token string, timeout time.Duration) ([]byte, int, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", clineAuthHeader(token))
	req.Header.Set("Accept", "application/json")
	for k, v := range providers.ClineIdentityHeaders(updater.CurrentVersion, nil) {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return raw, resp.StatusCode, nil
}

type clineCatalogRow struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Architecture *struct {
		Modality         string   `json:"modality"`
		OutputModalities []string `json:"output_modalities"`
	} `json:"architecture"`
}

type clineRecommendedPayload struct {
	Recommended []clineCatalogRow `json:"recommended"`
	Free        []clineCatalogRow `json:"free"`
	ClinePass   []clineCatalogRow `json:"clinePass"`
	ClineCloud  []clineCatalogRow `json:"clineCloud"`
}

// parseClineCatalog turns a catalogue body into model rows.
//
// A model is admitted on the full catalogue when it does not explicitly declare a
// non-text output modality. Rows that omit architecture entirely are kept, so an
// upstream schema change cannot silently empty the catalogue — a shorter list is
// recoverable, an empty one is not.
func parseClineCatalog(raw []byte, isPass bool) []clineModelItem {
	var rows []clineCatalogRow
	if isPass {
		var payload clineRecommendedPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			return nil
		}
		rows = payload.ClinePass
	} else {
		// The full catalogue may be a bare array or wrapped in {"data":[...]}.
		var wrapped struct {
			Data []clineCatalogRow `json:"data"`
		}
		if err := json.Unmarshal(raw, &wrapped); err == nil && len(wrapped.Data) > 0 {
			rows = wrapped.Data
		} else if err := json.Unmarshal(raw, &rows); err != nil {
			return nil
		}
	}
	seen := make(map[string]bool, len(rows))
	out := make([]clineModelItem, 0, len(rows))
	for _, row := range rows {
		id := strings.TrimSpace(row.ID)
		if id == "" || seen[id] {
			continue
		}
		if isPass {
			if !strings.HasPrefix(id, clinePassModelPrefix) {
				continue
			}
		} else {
			// ClinePass rows belong to the sibling provider.
			if strings.HasPrefix(id, clinePassModelPrefix) {
				continue
			}
			if !clineHasTextOutput(row) {
				continue
			}
		}
		seen[id] = true
		out = append(out, clineModelItem{ID: id, Name: clineDisplayName(row)})
	}
	return out
}

func clineDisplayName(row clineCatalogRow) string {
	if n := strings.TrimSpace(row.Name); n != "" {
		return n
	}
	return strings.TrimSpace(row.ID)
}

func clineHasTextOutput(row clineCatalogRow) bool {
	if row.Architecture == nil {
		return true
	}
	if outs := row.Architecture.OutputModalities; len(outs) > 0 {
		for _, m := range outs {
			if strings.EqualFold(strings.TrimSpace(m), "text") {
				return true
			}
		}
		return false
	}
	// Legacy shape: "text+image->text". Only the output side matters.
	if modality := row.Architecture.Modality; modality != "" {
		if _, out, ok := strings.Cut(modality, "->"); ok {
			return strings.EqualFold(strings.TrimSpace(out), "text")
		}
	}
	return true
}

// sortClineModels orders by id so the list is stable across fetches; the upstream
// order is not documented and changes without notice.
func sortClineModels(items []clineModelItem) {
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
}

// clineAuthHeader applies the workos: prefix rule the same way
// chat.NormalizeProviderToken does: a WorkOS JWT rides the prefix, a ClinePass
// API key (clp_...) rides plain Bearer. Upstream parity:
// open-sse/shared/clineAuth.js getClineAccessToken.
func clineAuthHeader(token string) string {
	t := strings.TrimSpace(token)
	if !strings.HasPrefix(t, "workos:") && isClineWorkOSJWT(t) {
		return "workos:" + t
	}
	return t
}

func clineFallbackModels(isPass bool) []clineModelItem {
	if isPass {
		return []clineModelItem{}
	}
	out := make([]clineModelItem, 0, len(clineStaticFallbackModels))
	for _, id := range clineStaticFallbackModels {
		out = append(out, clineModelItem{ID: id, Name: id})
	}
	sortClineModels(out)
	return out
}

// filterClineNamespace keeps the two Cline namespaces disjoint on the live
// catalogue rows.
//
//   - clinepass keeps ONLY the cline-pass/* rows.
//   - cline keeps everything EXCEPT cline-pass/*.
//
// Rows that are not objects (an unexpected upstream shape) are dropped rather
// than passed through, because the caller merges them by id and a non-object
// would silently break that merge.
func filterClineNamespace(rows []any, isPass bool) []any {
	out := make([]any, 0, len(rows))
	for _, r := range rows {
		m, ok := r.(map[string]any)
		if !ok {
			continue
		}
		id, _ := m["id"].(string)
		isPassRow := strings.HasPrefix(id, clinePassModelPrefix)
		if isPass == isPassRow {
			out = append(out, r)
		}
	}
	return out
}
