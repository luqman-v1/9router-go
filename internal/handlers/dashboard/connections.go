package dashboard

import (
	json "encoding/json/v2"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

// HandleGetConnections handles GET /api/connections.
// Returns a JSON list of all connections with secrets stripped: connection
// `data` blobs carry apiKey/accessToken/refreshToken/authToken, and this
// endpoint is reachable with a low-privilege client API key — full rows must
// never leave the server (same sanitizer as the paged providers endpoint).
func (h *DashboardHandler) HandleGetConnections(w http.ResponseWriter, r *http.Request) {
	conns, err := h.Repo.GetProviderConnections("", false)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	sanitized := make([]map[string]any, 0, len(conns))
	for _, c := range conns {
		if c == nil {
			continue
		}
		sanitized = append(sanitized, sanitizeProviderConnection(c))
	}
	handlerutil.WriteJSON(w, http.StatusOK, sanitized)
}

// HandleGetProvidersClient handles GET /api/providers and GET /api/providers/client.
// Mirrors upstream 9router providers/client route: usage-eligible connections
// only, with provider/accountStatus filters, priority|provider sort, and
// page/pageSize pagination plus providerOptions and totals.
func (h *DashboardHandler) HandleGetProvidersClient(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	providerFilter := q.Get("provider")
	if providerFilter == "" {
		providerFilter = "all"
	}
	accountStatus := q.Get("accountStatus")
	if accountStatus == "" {
		accountStatus = "all"
	}
	sortMode := q.Get("sort")
	if sortMode == "" {
		sortMode = "priority"
	}
	page := parsePositiveIntQuery(q.Get("page"), 1)
	pageSize := parsePositiveIntQuery(q.Get("pageSize"), defaultProvidersPageSize)
	if pageSize > maxProvidersPageSize {
		pageSize = maxProvidersPageSize
	}

	conns, err := h.Repo.GetProviderConnections("", false)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	eligible := make([]*models.ProviderConnection, 0, len(conns))
	for _, c := range conns {
		if c != nil && isUsageEligibleConnection(c) {
			eligible = append(eligible, c)
		}
	}
	providerOptions := uniqueSortedProviders(eligible)
	providerFiltered := make([]*models.ProviderConnection, 0, len(eligible))
	for _, c := range eligible {
		if providerFilter == "all" || c.Provider == providerFilter {
			providerFiltered = append(providerFiltered, c)
		}
	}
	accountFiltered := make([]*models.ProviderConnection, 0, len(providerFiltered))
	now := time.Now().UTC()
	for _, c := range providerFiltered {
		// "active" means the account can serve a request, not that the toggle
		// is on. A credit-exhausted or cooldown-locked connection with
		// isActive=1 is not active, so filtering reads the same effective
		// status derivation as sanitizeProviderConnection.
		status, active := providers.ConnectionStatus(c.IsActive, c.Data)
		switch accountStatus {
		case "active":
			if !active {
				continue
			}
		case "inactive":
			if active {
				continue
			}
		case "error":
			// A hard failure — rejected credential, spent balance — which is
			// exactly the bucket StatusVariant paints red. A live throttle is
			// amber there and belongs to the cooldown filter instead, so the
			// two filters are separate operator queues.
			if providers.StatusVariant(c.IsActive, status) != "error" {
				continue
			}
		case "cooldown":
			// The rotation layer's own question, asked once per row: the
			// account-scoped parks the connection selector waits out. A
			// modelLock_* parks one model, not the account, and is not one.
			if until, ok := db.ConnectionBlockedUntil(c.Data); !ok || !now.Before(until) {
				continue
			}
		}
		accountFiltered = append(accountFiltered, c)
	}
	sortProviderConnections(accountFiltered, sortMode)

	total := len(accountFiltered)
	totalPages := 1
	if total > 0 {
		totalPages = (total + pageSize - 1) / pageSize
	}
	currentPage := page
	if currentPage > totalPages {
		currentPage = totalPages
	}
	start := (currentPage - 1) * pageSize
	end := start + pageSize
	if start > total {
		start = total
	}
	if end > total {
		end = total
	}
	pageConns := accountFiltered[start:end]
	sanitized := make([]map[string]any, 0, len(pageConns))
	for _, c := range pageConns {
		sanitized = append(sanitized, sanitizeProviderConnection(c))
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"connections":     sanitized,
		"providerOptions": providerOptions,
		"pagination": map[string]any{
			"page": currentPage, "pageSize": pageSize, "total": total, "totalPages": totalPages,
		},
		"totals": map[string]any{
			"eligibleConnections": len(eligible), "providerFilteredConnections": len(providerFiltered),
		},
	})
}

const (
	defaultProvidersPageSize = 20
	maxProvidersPageSize     = 500
)

// usageSupportedProviders mirrors upstream USAGE_SUPPORTED_PROVIDERS
// (registry features.usage).
var usageSupportedProviders = []string{
	"agy-acp", "antigravity", "autoclaw", "claude", "clinepass", "cloudflare-ai", "codebuddy-cn", "codebuddy-intl", "codex",
	"commandcode", "commandcode-go", "commandcode-goat", "deeprelay", "deepseek", "gemini-cli", "gemini-web", "github", "glm", "glm-cn",
	"grok-cli", "groq", "kimi", "kiro", "minimax", "minimax-cn", "minimax-code",
	"minimax-code-global", "ollama", "opendesign",
	"free-pi", "freebuff", "opencode-acp", "opencode-go", "opencode-zen", "qoder", "qoder-cn", "qoder-team", "synthetic", "trae",
	"vercel-ai-gateway", "xiaomi-mimo", "zed",
	"zcode",
}

// usageApikeyProviders mirrors upstream USAGE_APIKEY_PROVIDERS
// (registry features.usageApikey).
var usageApikeyProviders = []string{
	"clinepass", "cloudflare-ai", "codebuddy-cn", "codebuddy-intl", "commandcode", "commandcode-go", "commandcode-goat", "deeprelay", "deepseek", "gemini-web", "glm",
	"glm-cn", "groq", "kimi", "kiro", "minimax", "minimax-cn", "ollama",
	"free-pi", "freebuff", "opencode-go", "opencode-zen", "opendesign", "qoder", "qoder-cn", "qoder-team", "synthetic",
	"vercel-ai-gateway", "xiaomi-mimo",
}

func strSliceContains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

func isUsageEligibleConnection(c *models.ProviderConnection) bool {
	p := providers.ResolveAlias(c.Provider)
	if !strSliceContains(usageSupportedProviders, c.Provider) && !strSliceContains(usageSupportedProviders, p) {
		// A provider that reports its quota in response headers (issue
		// #2137) has a reading to show even when no usage fetcher exists for
		// it, so it belongs in the tracker like any other.
		return connectionHasQuotaHeaders(c)
	}
	return c.AuthType == "oauth" || c.AuthType == "mcode-lease" || strSliceContains(usageApikeyProviders, c.Provider) || strSliceContains(usageApikeyProviders, p)
}

// connectionHasQuotaHeaders reports whether a connection can feed the
// header-quota cache: its provider preset declares header names, or the
// connection's own providerSpecificData overrides them.
func connectionHasQuotaHeaders(c *models.ProviderConnection) bool {
	cfg, ok := providers.KnownProviders[providers.ResolveAlias(c.Provider)]
	if ok && cfg.QuotaHeaders.Enabled() {
		return true
	}
	if c.Data == "" {
		return false
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(c.Data), &data); err != nil {
		return false
	}
	psd, _ := data["providerSpecificData"].(map[string]any)
	names, ok := psd["quotaHeaders"].(map[string]any)
	return ok && len(names) > 0
}

func uniqueSortedProviders(conns []*models.ProviderConnection) []string {
	set := map[string]struct{}{}
	for _, c := range conns {
		set[c.Provider] = struct{}{}
	}
	out := make([]string, 0, len(set))
	for p := range set {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func sortProviderConnections(conns []*models.ProviderConnection, sortMode string) {
	order := map[string]int{}
	for i, p := range usageSupportedProviders {
		order[p] = i
	}
	priorityOf := func(c *models.ProviderConnection) int {
		if c.Priority != nil {
			return *c.Priority
		}
		return 0
	}
	sort.SliceStable(conns, func(i, j int) bool {
		a, b := conns[i], conns[j]

		// 1. Always group by Provider first so accounts of the same provider stay contiguous
		if a.Provider != b.Provider {
			oa, oka := order[a.Provider]
			if !oka {
				oa = len(order)
			}
			ob, okb := order[b.Provider]
			if !okb {
				ob = len(order)
			}
			if oa != ob {
				return oa < ob
			}
			return a.Provider < b.Provider
		}

		// 2. Within the same provider, sort by priority
		if pa, pb := priorityOf(a), priorityOf(b); pa != pb {
			return pa < pb
		}

		// 3. Tie-breaker by name ascending
		nameA := ""
		if a.Name != nil {
			nameA = *a.Name
		}
		nameB := ""
		if b.Name != nil {
			nameB = *b.Name
		}
		return nameA < nameB
	})
}

func parsePositiveIntQuery(v string, fallback int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
		return n
	}
	return fallback
}

var longTokenPattern = regexp.MustCompile(`[A-Za-z0-9_-]{32,}`)
