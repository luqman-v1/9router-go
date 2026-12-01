package dashboard

import (
	"9router/proxy/internal/browsercookies"
	"9router/proxy/internal/connlimit"
	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/updater"
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/samber/lo"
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
	for _, c := range providerFiltered {
		// "active" means the account can serve a request, not that the toggle
		// is on. A credit-exhausted or cooldown-locked connection with
		// isActive=1 is not active, so filtering reads the same effective
		// status derivation as sanitizeProviderConnection.
		_, active := providers.ConnectionStatus(c.IsActive, c.Data)
		if accountStatus == "active" && !active {
			continue
		}
		if accountStatus == "inactive" && active {
			continue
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
	"agy-acp", "antigravity", "claude", "clinepass", "cloudflare-ai", "codebuddy-cn", "codebuddy-intl", "codex",
	"commandcode", "commandcode-goat", "deeprelay", "deepseek", "gemini-cli", "gemini-web", "github", "glm", "glm-cn",
	"grok-cli", "groq", "kimi", "kiro", "minimax", "minimax-cn", "minimax-code",
	"minimax-code-global", "ollama", "opendesign",
	"free-pi", "freebuff", "opencode-go", "opencode-zen", "qoder", "qoder-cn", "qoder-team", "trae",
	"vercel-ai-gateway", "xiaomi-mimo", "zed",
	"zcode",
}

// usageApikeyProviders mirrors upstream USAGE_APIKEY_PROVIDERS
// (registry features.usageApikey).
var usageApikeyProviders = []string{
	"clinepass", "cloudflare-ai", "codebuddy-cn", "codebuddy-intl", "commandcode", "commandcode-goat", "deeprelay", "deepseek", "gemini-web", "glm",
	"glm-cn", "groq", "kimi", "kiro", "minimax", "minimax-cn", "ollama",
	"free-pi", "freebuff", "opencode-go", "opencode-zen", "opendesign", "qoder", "qoder-cn", "qoder-team",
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
		return false
	}
	return c.AuthType == "oauth" || c.AuthType == "mcode-lease" || strSliceContains(usageApikeyProviders, c.Provider) || strSliceContains(usageApikeyProviders, p)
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

// maskConnectionName mirrors upstream maskName: long token-like names are truncated.
func maskConnectionName(name string) string {
	if handlerutil.RuneCount(name) > 16 && longTokenPattern.MatchString(name) {
		return handlerutil.RunePrefix(name, 8) + "***"
	}
	return name
}

// maskConnectionSecret renders a stored credential as a non-reversible hint for
// the edit-connection form (issue #154): enough to confirm *which* key is on
// file, never enough to replay it. Same shape as maskClientKey, which the
// dashboard already uses for client API keys.
//
// The mask keeps the credential's exact length. Collapsing the middle to a
// single ellipsis told the reader two things it had no business knowing: that
// the secret was longer than twelve characters, and roughly how much longer. A
// mask whose length tracks the thing it hides is not a mask — it is a length
// oracle.
func maskConnectionSecret(secret string) string {
	n := handlerutil.RuneCount(secret)
	if n <= 12 {
		return "***"
	}
	const prefix = 6
	const suffix = 4
	return handlerutil.RunePrefix(secret, prefix) +
		strings.Repeat("•", n-prefix-suffix) +
		handlerutil.RuneSuffix(secret, suffix)
}

// connectionSecretHint returns the credential a connection actually
// authenticates with, in the precedence the runtime uses: the OAuth access
// token first (falling back to the mirrored apiKey), then the plain apiKey.
func connectionSecretHint(data map[string]any) string {
	for _, field := range []string{"accessToken", "apiKey"} {
		if v, ok := data[field].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

// sanitizeProviderConnection mirrors upstream sanitize(): only safe fields,
// secrets in data JSON never leave the server.
func sanitizeProviderConnection(c *models.ProviderConnection) map[string]any {
	safe := map[string]any{
		"id": c.ID, "provider": c.Provider, "authType": c.AuthType,
		"isActive": c.IsActive, "createdAt": c.CreatedAt, "updatedAt": c.UpdatedAt,
	}
	if c.Name != nil {
		safe["name"] = maskConnectionName(*c.Name)
	}
	if c.Email != nil {
		safe["email"] = *c.Email
	}
	if c.Priority != nil {
		safe["priority"] = *c.Priority
	}
	if strings.TrimSpace(c.Data) == "" {
		return safe
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(c.Data), &data); err != nil || data == nil {
		return safe
	}

	// Issue #154: the edit-connection form needs to show which credential is on
	// file so a blank field can mean "keep the current one". accessToken wins
	// where present, because that is the credential an OAuth connection
	// actually sends and usage_credentials.go falls back only the other way.
	// Only the mask leaves the server — the raw secret stays dropped.
	if secret := connectionSecretHint(data); secret != "" {
		safe["apiKeyMasked"] = maskConnectionSecret(secret)
	}
	for _, f := range []string{
		"displayName", "defaultModel", "testStatus", "lastError", "lastErrorAt",
		"errorCode", "expiresAt", "lastUsedAt", "consecutiveUseCount",
		"globalPriority", "plan", "message",
		// Operational (non-secret) state the dashboard renders: cooldown
		// badges (⏱), quota/rate-limit panels, model assignment. Secret
		// keys (apiKey/accessToken/refreshToken/authToken/...) stay dropped.
		"backoffLevel", "rateLimitedUntil", "rateLimit", "rateLimitsByModel",
		"ignoreRateLimit",
		"freebuffModel", "assignedModel", "freebucks", "allowPrivateNetworking",
	} {
		if v, ok := data[f]; ok && v != nil {
			if f == "lastError" {
				if m, isMap := v.(map[string]any); isMap {
					if msg, ok := m["message"].(string); ok && msg != "" {
						safe[f] = msg
					} else if errText, ok := m["error"].(string); ok && errText != "" {
						safe[f] = errText
					} else if b, err := json.Marshal(m); err == nil {
						safe[f] = string(b)
					} else {
						safe[f] = fmt.Sprintf("%v", v)
					}
					if mdl, ok := m["model"].(string); ok && mdl != "" {
						safe["lastErrorModel"] = mdl
					}
					if src, ok := m["source"].(string); ok && src != "" {
						safe["lastErrorSource"] = src
					}
				} else if s, isStr := v.(string); isStr {
					safe[f] = s
				} else {
					safe[f] = fmt.Sprintf("%v", v)
				}
			} else {
				safe[f] = v
			}
		}
	}
	for k, v := range data {
		if strings.HasPrefix(k, "modelLock_") && v != nil {
			safe[k] = v
		}
	}
	if psd, ok := data["providerSpecificData"].(map[string]any); ok {
		out := map[string]any{}
		for _, f := range []string{
			"baseUrl", "azureEndpoint", "deployment", "apiVersion", "accountId",
			// Vertex: which path version the connection targets (v1 or v1beta1).
			// Not secret, and without it the edit form reopens with the
			// version blanked, so the operator cannot tell which is set.
			"vertexApiVersion",
			"region", "projectId", "resourceUrl", "proxyPoolId",
			"connectionProxyEnabled", "connectionProxyUrl", "connectionNoProxy",
			"githubLogin", "githubName", "githubEmail", "githubUserId",
			"username", "firstName", "lastName", "authMethod", "authKind",
			"profileArn", "accessKeyId", "profile",
			"disabledKinds", "mediaEnabled", "isMediaActive",
			// The edit form's per-account model allowlist. Model ids are not
			// secret, and without them the Codex model-scope editor reopens with
			// every box unchecked even though the pin was saved.
			"enabledModels",
			// Codex: the resolved ChatGPT plan the row shows as a badge and
			// the router ranks rotation on. A tier label is not a secret, and
			// without it the row could not say which seat it is.
			"chatgptPlanType",
		} {
			if v, ok := psd[f]; ok && v != nil {
				out[f] = v
			}
		}
		if len(out) > 0 {
			safe["providerSpecificData"] = out
		}
	}
	safe["mediaEnabled"] = models.IsConnectionMediaActive(c.Data)
	safe["isMediaActive"] = models.IsConnectionMediaActive(c.Data)
	// Effective status: the toggle being on is not evidence the account
	// works. Derived from testStatus + live cooldown + stored lastError with
	// the same vocabulary the request path uses, so the dashboard stops
	// counting a credit-exhausted account as connected.
	testStatus, _ := safe["testStatus"].(string)
	lastError, _ := safe["lastError"].(string)
	cooldown := providers.HasActiveCooldown(c.Data)
	effective := providers.EffectiveStatusWithError(c.IsActive, testStatus, cooldown, lastError)
	safe["effectiveStatus"] = effective
	safe["isEffectivelyActive"] = providers.IsEffectivelyActiveWithError(c.IsActive, testStatus, cooldown, lastError)
	safe["statusVariant"] = providers.StatusVariant(c.IsActive, effective)
	return safe
}

// createConnectionRequest is the POST /api/connections body. Beyond the legacy
// id/provider/authType/name/apiKey/data fields it accepts what the dashboard
// add-key modal sends, mirroring upstream POST /api/providers: priority,
// providerSpecificData, testStatus and proxyPoolId.
type createConnectionRequest struct {
	ID           string `json:"id"`
	Provider     string `json:"provider"`
	AuthType     string `json:"authType"`
	Name         string `json:"name"`
	DisplayName  string `json:"displayName"`
	APIKey       string `json:"apiKey"`
	TestStatus   string `json:"testStatus"`
	ProxyPoolID  string `json:"proxyPoolId"`
	Priority     *int   `json:"priority"`
	DefaultModel string `json:"defaultModel"`
	// IgnoreRateLimit carries the operator's bypass flag straight into the
	// data blob, mirroring what PUT /api/connections/{id} accepts.
	IgnoreRateLimit      bool           `json:"ignoreRateLimit"`
	ProviderSpecificData map[string]any `json:"providerSpecificData"`
	Data                 any            `json:"data"`
	// AllowOverwrite (or its legacy `overwrite` spelling) states that a
	// name collision is intended. A request carrying an id is already an
	// explicit edit and never needs the flag.
	AllowOverwrite bool `json:"allowOverwrite"`
	Overwrite      bool `json:"overwrite"`
	// Replace states that a duplicate-account collision is intended: the
	// existing connection is refreshed in place instead of a second row being
	// inserted for the same account.
	Replace                bool `json:"replace"`
	AllowPrivateNetworking bool `json:"allowPrivateNetworking"`
}

// isCompatibleNodeProviderID reports whether providerID names a custom
// provider node rather than a registry provider.
func isCompatibleNodeProviderID(providerID string) bool {
	return strings.HasPrefix(providerID, "openai-compatible-") ||
		strings.HasPrefix(providerID, "anthropic-compatible-") ||
		strings.HasPrefix(providerID, "custom-embedding-")
}

// HandleCreateConnection handles POST /api/connections.
// Builds the connection data payload (apiKey + providerSpecificData +
// testStatus + proxyPoolId) and inserts the row with an explicit priority.
func (h *DashboardHandler) HandleCreateConnection(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer r.Body.Close()

	var req createConnectionRequest
	if len(body) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
	}

	if req.Provider == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing provider")
		return
	}
	// An id in the body means the caller is editing a known connection; its
	// absence is what makes this a create, and a create must not quietly
	// replace an existing one.
	explicitID := req.ID != ""
	if !explicitID {
		req.ID = uuid.New().String()
	}
	if req.AuthType == "" {
		req.AuthType = "apikey"
	}
	name := req.Name
	if name == "" {
		name = req.DisplayName
	}

	dataMap, rawData := decodeConnectionData(req.Data)
	if dataMap == nil {
		dataMap = make(map[string]any)
	}

	apiKey := req.APIKey
	if apiKey == "" {
		if k, ok := dataMap["apiKey"].(string); ok {
			apiKey = k
		}
	}
	if apiKey != "" {
		// gemini-web's credential is the whole site Cookie header, and the
		// modal hands it over as apiKey. A paste is often a Cookie-Editor JSON
		// export, so render it once here: the row, every later probe and every
		// chat turn then read the header form. A malformed export is refused at
		// the boundary rather than stored and sent to the site as a header it
		// cannot read. deepseek-web, grok-web, perplexity-web and uc-web are
		// excluded: their apiKey is a token or a single cookie value, not a
		// header, so the JSON-cookie parser must not read it.
		if req.Provider == "gemini-web" {
			normalized, err := browsercookies.NormalizeCookieHeaderInput(apiKey)
			if err != nil {
				handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			apiKey = normalized
		}
		dataMap["apiKey"] = apiKey
	}
	if len(req.ProviderSpecificData) > 0 {
		dataMap["providerSpecificData"] = req.ProviderSpecificData
	}
	if req.TestStatus != "" {
		dataMap["testStatus"] = req.TestStatus
	}
	if req.ProxyPoolID != "" {
		dataMap["proxyPoolId"] = req.ProxyPoolID
	}
	// Upstream POST /api/providers stores the compatible node's default model
	// alongside the key (AddApiKeyModal sends defaultModel for compatible nodes).
	if req.DefaultModel != "" {
		dataMap["defaultModel"] = req.DefaultModel
	}
	if req.AllowPrivateNetworking {
		dataMap["allowPrivateNetworking"] = true
	}
	if req.IgnoreRateLimit {
		dataMap["ignoreRateLimit"] = true
	}

	// Upstream POST /api/providers rebuilds providerSpecificData from the node
	// row for compatible providers: the node owns the public prefix, endpoint
	// and name. If a connection is stored without them, /v1/models falls back
	// to the internal "openai-compatible-chat-<uuid>" id, which is not a model
	// alias any client can use. Keep unrelated keys the modal sent (for example
	// assignedModel) while replacing the node-owned ones.
	if isCompatibleNodeProviderID(req.Provider) {
		node, nodeData, err := h.Repo.GetProviderNodeByID(req.Provider)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if node == nil {
			handlerutil.WriteJSONError(w, http.StatusNotFound, "Provider node not found")
			return
		}
		if nodeData == nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, "Provider node data is invalid")
			return
		}
		psd, _ := dataMap["providerSpecificData"].(map[string]any)
		if psd == nil {
			psd = make(map[string]any)
		}
		psd["prefix"] = nodeData.Prefix
		nodeType := ""
		if node.Type != nil {
			nodeType = *node.Type
		}
		if nodeType == "openai-compatible" {
			psd["apiType"] = nodeData.APIType
		} else {
			delete(psd, "apiType")
		}
		psd["baseUrl"] = nodeData.BaseURL
		if node.Name != nil {
			psd["nodeName"] = *node.Name
		}
		// Switching a node back to Chat Completions or Responses removes the
		// business template from the connection; a custom JSON node's template
		// is copied in from the node row, not taken from what the client sent.
		setConnCustomJSON(psd, storedCustomJSON(nodeData.APIType, nodeData.CustomJSON))
		dataMap["providerSpecificData"] = psd
	}

	dataStr := rawData
	if len(dataMap) > 0 {
		encoded, err := json.Marshal(dataMap)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to encode connection data")
			return
		}
		dataStr = string(encoded)
	}

	// A create that reuses a name that is already in use used to replace the
	// stored key without a word: a script naming rows "Key 1", "Key 2", … kept
	// the existing pool entries and handed back a success. A caller that means
	// "change the key behind this name" passes an id or an explicit overwrite;
	// everyone else gets a typed 409 naming the row that would have been
	// replaced. #4311
	if !explicitID && req.AuthType == "apikey" && name != "" {
		existing, err := h.Repo.GetProviderConnectionByName(req.Provider, req.AuthType, name)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if existing != nil {
			if !req.AllowOverwrite && !req.Overwrite {
				handlerutil.WriteJSON(w, http.StatusConflict, map[string]any{
					"error": "A connection named \"" + name + "\" already exists for provider \"" +
						req.Provider + "\". Pass allowOverwrite: true to replace it.",
					"code":         "PROVIDER_NAME_CONFLICT",
					"existingId":   existing.ID,
					"existingName": existing.Name,
				})
				return
			}
			// Overwriting rewrites the row in place, keeping its id and its
			// place in the rotation; adding a second row with the same name would
			// leave the account picker with two candidates it cannot tell apart.
			if err := h.Repo.ReplaceProviderConnectionPayload(r.Context(), existing.ID, name, dataStr); err != nil {
				handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}
			handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
				"status":   "ok",
				"id":       existing.ID,
				"replaced": existing.ID,
			})
			return
		}
	}

	// Re-running an OAuth flow for an account that is already connected used to
	// insert a second row. That is not cosmetic: the account fallback logic
	// walks connections in order and locks the failing one per model, so a
	// duplicate makes the router "fall back" to the same account's quota and
	// lock it twice.
	//
	// The default is to refuse with a 409 naming the row that already holds
	// this account, so the UI can offer "update that account instead" rather
	// than dead-ending. `replace: true` refreshes the existing connection in
	// place, keeping its id and priority and clearing the model locks that
	// described the old token.
	if !explicitID {
		if dup, dupData := h.findDuplicateConnection(req.Provider, dataMap); dup != nil {
			if !req.Replace {
				handlerutil.WriteJSON(w, http.StatusConflict, map[string]any{
					"error": "This account is already connected.",
					"code":  "duplicate",
					"duplicate": map[string]any{
						"existingId":   dup.ID,
						"existingName": connectionDisplayName(dup),
						"identityKind": IdentityOf(req.Provider, dupData).Kind,
					},
				})
				return
			}
			// Replace in place: the old failure state described the old token,
			// so keeping it would leave a healthy account cooling down.
			if err := h.Repo.ClearConnectionModelLocks(r.Context(), dup.ID); err != nil {
				handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}
			if err := h.Repo.ReplaceProviderConnectionPayload(r.Context(), dup.ID, connectionDisplayName(dup), dataStr); err != nil {
				handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}
			handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
				"status":     "ok",
				"id":         dup.ID,
				"replaced":   true,
				"connection": sanitizeProviderConnection(dup),
			})
			return
		}
	}

	if err := h.Repo.CreateProviderConnectionFull(r.Context(), req.ID, req.Provider, req.AuthType, name, req.Priority, dataStr); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"id":     req.ID,
	})
}

// decodeConnectionData normalises the legacy `data` field into a mutable map
// plus the raw string form for payloads that are not a JSON object (those are
// stored verbatim, as before).
func decodeConnectionData(data any) (map[string]any, string) {
	switch d := data.(type) {
	case nil:
		return nil, ""
	case string:
		var m map[string]any
		if err := json.Unmarshal([]byte(d), &m); err == nil {
			return m, ""
		}
		return nil, d
	case map[string]any:
		return d, ""
	default:
		encoded, err := json.Marshal(d)
		if err != nil {
			return nil, ""
		}
		var m map[string]any
		if err := json.Unmarshal(encoded, &m); err == nil {
			return m, ""
		}
		return nil, string(encoded)
	}
}

// HandleUpdateConnection handles PUT /api/connections/{id}.
// Parses name, priority, isActive, data and calls UpdateProviderConnection or SetConnectionStatus.
func (h *DashboardHandler) HandleUpdateConnection(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing connection id")
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer r.Body.Close()

	var rawBody map[string]any
	if err := json.Unmarshal(body, &rawBody); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	existing, err := h.Repo.GetProviderConnectionByID(id)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if existing == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "connection not found")
		return
	}

	_, hasName := rawBody["name"]
	_, hasPriority := rawBody["priority"]
	_, hasData := rawBody["data"]
	_, hasPSD := rawBody["providerSpecificData"]
	_, hasAssignedModel := rawBody["assignedModel"]
	_, hasProxyPool := rawBody["proxyPoolId"]
	_, hasAllowPrivate := rawBody["allowPrivateNetworking"]
	hasIgnoreRateLimit := false
	var ignoreRateLimitVal bool
	if v, ok := rawBody["ignoreRateLimit"].(bool); ok {
		hasIgnoreRateLimit = true
		ignoreRateLimitVal = v
	}
	hasMediaEnabled := false
	var mediaEnabledVal bool
	if v, ok := rawBody["mediaEnabled"].(bool); ok {
		hasMediaEnabled = true
		mediaEnabledVal = v
	}
	hasIsMediaActive := false
	var isMediaActiveVal bool
	if v, ok := rawBody["isMediaActive"].(bool); ok {
		hasIsMediaActive = true
		isMediaActiveVal = v
	}
	hasDisabledKinds := false
	var disabledKindsVal []string
	if dk, ok := rawBody["disabledKinds"].([]any); ok {
		hasDisabledKinds = true
		for _, item := range dk {
			if s, ok := item.(string); ok {
				disabledKindsVal = append(disabledKindsVal, s)
			}
		}
	} else if dk, ok := rawBody["disabledKinds"].([]string); ok {
		hasDisabledKinds = true
		disabledKindsVal = dk
	}
	// Issue #154: rotating the credential from the edit modal. Blank (or
	// whitespace-only) means "keep the stored key" — the modal shows it as a
	// mask and sends nothing when the user did not type one.
	newAPIKey := ""
	if s, ok := rawBody["apiKey"].(string); ok {
		newAPIKey = strings.TrimSpace(s)
	}
	hasAPIKey := newAPIKey != ""
	a, hasIsActive := rawBody["isActive"].(bool)

	// Upstream normalizeProxyPoolUpdate: null/""/"__none__" unbinds, anything
	// else must reference an existing pool.
	proxyPoolID := ""
	unbindProxyPool := false
	if hasProxyPool {
		switch v := rawBody["proxyPoolId"].(type) {
		case nil:
			unbindProxyPool = true
		case string:
			trimmed := strings.TrimSpace(v)
			if trimmed == "" || trimmed == "__none__" {
				unbindProxyPool = true
			} else {
				proxyPoolID = trimmed
			}
		default:
			unbindProxyPool = true
		}
		if proxyPoolID != "" {
			pool, perr := h.Repo.GetProxyPool(proxyPoolID)
			if perr != nil || pool == nil {
				handlerutil.WriteJSONError(w, http.StatusBadRequest, "Proxy pool not found")
				return
			}
		}
	}

	// Fast path: if only updating active status
	if hasIsActive && !hasName && !hasPriority && !hasData && !hasPSD && !hasAssignedModel && !hasProxyPool && !hasAPIKey && !hasAllowPrivate && !hasMediaEnabled && !hasIsMediaActive && !hasDisabledKinds && !hasIgnoreRateLimit {
		if err := h.Repo.SetConnectionStatus(id, a); err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if a {
			chat.ClearCodexQuotaBlock(id)
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "id": id, "isActive": a})
		return
	}

	name := ""
	if n, ok := rawBody["name"].(string); ok && n != "" {
		name = n
	} else if existing.Name != nil {
		name = *existing.Name
	}
	// A NULL priority must stay NULL. Defaulting it to 0 would sort this row
	// ahead of every other account (0 beats every positive rank) and silently
	// promote it to the top of the rotation on any unrelated edit — rename,
	// proxy assignment, model assignment.
	priority := existing.Priority
	if p, ok := rawBody["priority"].(float64); ok {
		priority = lo.ToPtr(int(p))
	}
	isActive := existing.IsActive == 1
	if hasIsActive {
		isActive = a
	}

	dataStr := existing.Data
	if hasData || hasPSD || hasAssignedModel || hasProxyPool || hasAPIKey || hasAllowPrivate || hasMediaEnabled || hasIsMediaActive || hasDisabledKinds || hasIgnoreRateLimit {
		dataMap := make(map[string]any)
		if existing.Data != "" {
			_ = json.Unmarshal([]byte(existing.Data), &dataMap)
		}

		if hasData && rawBody["data"] != nil {
			switch d := rawBody["data"].(type) {
			case string:
				var m map[string]any
				if err := json.Unmarshal([]byte(d), &m); err == nil {
					for k, v := range m {
						if k == "providerSpecificData" {
							if psd, ok := v.(map[string]any); ok {
								mergeMapField(dataMap, "providerSpecificData", psd)
								continue
							}
						}
						dataMap[k] = v
					}
				} else {
					dataStr = d
				}
			case map[string]any:
				for k, v := range d {
					if k == "providerSpecificData" {
						if psd, ok := v.(map[string]any); ok {
							mergeMapField(dataMap, "providerSpecificData", psd)
							continue
						}
					}
					dataMap[k] = v
				}
			}
		}

		// Issue #154: credential rotation. Only the key itself is replaced —
		// testStatus/lastError stay whatever the last probe decided. The modal
		// clears them explicitly once it has validated the new key against the
		// provider, which is the only evidence that justifies marking the row
		// active again (upstream EditConnectionModal sends testStatus).
		if hasAPIKey {
			dataMap["apiKey"] = newAPIKey
		}

		if hasPSD {
			if psd, ok := rawBody["providerSpecificData"].(map[string]any); ok {
				mergeMapField(dataMap, "providerSpecificData", psd)
			}
		}

		if hasAssignedModel {
			if am, ok := rawBody["assignedModel"].(string); ok {
				dataMap["assignedModel"] = am
			} else if rawBody["assignedModel"] == nil {
				delete(dataMap, "assignedModel")
			}
		}

		if hasProxyPool {
			// Write both locations: upstream keeps the binding in
			// providerSpecificData.proxyPoolId, while this backend's chat
			// resolver reads the top-level proxyPoolId.
			if unbindProxyPool {
				delete(dataMap, "proxyPoolId")
				if psd, ok := dataMap["providerSpecificData"].(map[string]any); ok {
					delete(psd, "proxyPoolId")
				}
			} else {
				dataMap["proxyPoolId"] = proxyPoolID
				mergeMapField(dataMap, "providerSpecificData", map[string]any{"proxyPoolId": proxyPoolID})
			}
		}

		if hasAllowPrivate {
			if v, ok := rawBody["allowPrivateNetworking"].(bool); ok && v {
				dataMap["allowPrivateNetworking"] = true
			} else {
				delete(dataMap, "allowPrivateNetworking")
			}
		}

		if hasIgnoreRateLimit {
			// Same shape as allowPrivateNetworking: false removes the field so
			// a cleared toggle does not leave a stale false in the blob.
			if ignoreRateLimitVal {
				dataMap["ignoreRateLimit"] = true
			} else {
				delete(dataMap, "ignoreRateLimit")
			}
		}

		if hasMediaEnabled {
			dataMap["mediaEnabled"] = mediaEnabledVal
			if psd, ok := dataMap["providerSpecificData"].(map[string]any); ok && psd != nil {
				psd["mediaEnabled"] = mediaEnabledVal
			}
		}

		if hasIsMediaActive {
			dataMap["isMediaActive"] = isMediaActiveVal
			if psd, ok := dataMap["providerSpecificData"].(map[string]any); ok && psd != nil {
				psd["isMediaActive"] = isMediaActiveVal
			}
		}

		if hasDisabledKinds {
			dataMap["disabledKinds"] = disabledKindsVal
			if psd, ok := dataMap["providerSpecificData"].(map[string]any); ok && psd != nil {
				psd["disabledKinds"] = disabledKindsVal
			}
		}

		if b, err := json.Marshal(dataMap); err == nil {
			dataStr = string(b)
		}
	}

	if err := h.Repo.UpdateProviderConnection(id, name, priority, isActive, dataStr); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if hasIsActive && a {
		chat.ClearCodexQuotaBlock(id)
	}
	// The edit may have changed the node's baseUrl or the credential; the
	// cached catalogue belongs to the previous configuration.
	liveModelsCatalog.invalidate(id)

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"status":        "ok",
		"id":            id,
		"isActive":      isActive,
		"mediaEnabled":  models.IsConnectionMediaActive(dataStr),
		"isMediaActive": models.IsConnectionMediaActive(dataStr),
	})
}

// HandleReorderConnection handles POST /api/connections/{id}/reorder.
// Body: {"direction": "up"|"down"}.
//
// The whole swap plus the 1..N renumbering happens in one SQLite transaction,
// so the pool can never end up with two rows sharing a priority. See
// Repo.ReorderProviderConnections for why the previous two-PUT client swap was
// not safe.
func (h *DashboardHandler) HandleReorderConnection(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing connection id")
		return
	}

	raw, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	var body struct {
		Direction string `json:"direction"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	direction := 0
	switch strings.ToLower(strings.TrimSpace(body.Direction)) {
	case "up":
		direction = -1
	case "down":
		direction = 1
	default:
		handlerutil.WriteJSONError(w, http.StatusBadRequest, `direction must be "up" or "down"`)
		return
	}

	conn, err := h.Repo.GetProviderConnectionByID(id)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if conn == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "connection not found")
		return
	}

	if err := h.Repo.ReorderProviderConnections(conn.Provider, id, direction); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	conns, err := h.Repo.GetProviderConnections(conn.Provider, false)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "id": id, "connections": conns})
}

func mergeMapField(target map[string]any, key string, source map[string]any) {
	existing, _ := target[key].(map[string]any)
	if existing == nil {
		existing = make(map[string]any)
	}
	for k, v := range source {
		existing[k] = v
	}
	target[key] = existing
}

// HandleExportProviderKeys handles GET /api/providers/{id}/export-keys.
// Returns all stored connections for a given provider with unmasked raw credentials.
// Matches upstream decolua/9router#4889 exportProviderKeys contract.
func (h *DashboardHandler) HandleExportProviderKeys(w http.ResponseWriter, r *http.Request) {
	providerID := getURLParam(r, "id")
	if providerID == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "Provider ID required")
		return
	}

	conns, err := h.Repo.GetProviderConnections(providerID, false)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	type exportedKey struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		AuthType string `json:"authType"`
		Key      string `json:"key"`
	}

	exported := make([]exportedKey, 0, len(conns))
	for _, c := range conns {
		if c == nil {
			continue
		}
		var data map[string]any
		if c.Data != "" {
			_ = json.Unmarshal([]byte(c.Data), &data)
		}
		key := ""
		if data != nil {
			if k, ok := data["apiKey"].(string); ok && k != "" {
				key = k
			} else if tok, ok := data["accessToken"].(string); ok && tok != "" {
				key = tok
			}
		}

		name := ""
		if c.Name != nil && *c.Name != "" {
			name = *c.Name
		} else if c.Email != nil && *c.Email != "" {
			name = *c.Email
		} else {
			name = c.ID
		}

		exported = append(exported, exportedKey{
			ID:       c.ID,
			Name:     name,
			AuthType: c.AuthType,
			Key:      key,
		})
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"connections": exported,
	})
}

// HandleDeleteConnection handles DELETE /api/connections/{id}.
// Calls DeleteProviderConnectionWithCount and prunes combos when the last
// connection for a non-keyless provider is removed.
func (h *DashboardHandler) HandleDeleteConnection(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing connection id")
		return
	}

	provider, remaining, err := h.Repo.DeleteProviderConnectionWithCount(r.Context(), id)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	connlimit.Close(id) // release breaker/backoff state so nothing leaks
	liveModelsCatalog.invalidate(id)
	if provider != "" && remaining == 0 {
		h.pruneDeletedProviderFromCombosBestEffort(r.Context(), provider)
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "id": id})
}

// HandleGetConnectionModels handles GET /api/providers/{id}/models.
// Mirrors upstream src/app/api/providers/[id]/models/route.js for
// OpenAI/Anthropic-compatible connections: the id is a connection id whose
// provider must be an openai-compatible-*/anthropic-compatible-* node. The
// node baseUrl is probed for GET /models (upstream parity: OpenAI uses
// Bearer, Anthropic strips a /messages suffix and sends x-api-key +
// anthropic-version plus Bearer). Other providers answer 400.
func (h *DashboardHandler) HandleGetConnectionModels(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing connection id")
		return
	}
	// Reopening the panel, a double click and the free-only press right after a
	// plain import all ask the same question within seconds. serve collapses
	// them into one upstream call and replays the answer for a minute, so the
	// second open of a 460-model catalogue is not another 2.6 s round trip.
	// Cache-Control: no-store below is set by the JSON writers; the replay sets
	// X-Models-Cache so a hit is visible in the network panel.
	liveModelsCatalog.serve(w, r, id, func(cw http.ResponseWriter, cr *http.Request) {
		h.writeConnectionModels(cw, cr, id)
	})
}

// withModelCapabilities enriches a provider's live catalogue with the
// capability block the pickers render. The live feeds answer with their own
// field names — `isVL` vs `vision`, `contextLength` vs `context_length` — and a
// client that reads only one spelling shows a model with no icons and no
// limits. One normalisation here keeps every live branch (claude, anthropic,
// zed, cline/clinepass, commandcode, the ModelsListURL aggregators, github,
// codebuddy and qoder) agreeing with GET /api/models/caps, which resolves the
// same tables server-side.
//
// Existing non-nil values are never overwritten: a feed that states its own
// window or its own reasoning flag is the provider's number, not a guess.
func withModelCapabilities(provider string, models any) []map[string]any {
	items := modelItemsAsMaps(models)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		id := modelItemID(item)
		if id == "" {
			continue
		}
		caps := providers.GetCapabilitiesForModel(provider, id)
		levels := providers.GetThinkingLevels(provider, id)
		setMissing(item, "contextLength", caps.ContextWindow)
		setMissing(item, "isVL", caps.Vision)
		setMissing(item, "isReasoning", caps.Reasoning)
		if len(levels) > 0 {
			setMissing(item, "thinking_levels", levels)
		}
		out = append(out, item)
	}
	return out
}

// modelItemsAsMaps converts whatever shape a branch holds its catalogue in into
// the map form the enrichment writes into. Typed structs (ZedModel, CopilotModel,
// clineModelItem) go through their JSON tags; `[]any` and `[]map[...]any` are
// already there.
func modelItemsAsMaps(models any) []map[string]any {
	switch typed := models.(type) {
	case nil:
		return nil
	case []map[string]any:
		return typed
	case []any:
		out := make([]map[string]any, 0, len(typed))
		for _, entry := range typed {
			if m, ok := entry.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	raw, err := json.Marshal(models)
	if err != nil {
		return nil
	}
	var out []map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

// modelItemID reads a catalogue entry's id under the three spellings the live
// feeds use.
func modelItemID(item map[string]any) string {
	for _, key := range [...]string{"id", "slug", "model"} {
		if s, ok := item[key].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

// setMissing writes value under key only when the key is absent or nil, so an
// upstream-stated field survives the enrichment.
func setMissing(item map[string]any, key string, value any) {
	if current, ok := item[key]; ok && current != nil {
		return
	}
	item[key] = value
}

// writeConnectionModels is HandleGetConnectionModels with the connection id
// already resolved. The split exists because model sync (POST
// /api/models/sync) needs the same discovery for a connection it selected
// itself, and a second copy of this provider-by-provider chain would be free
// to drift from the one the dashboard imports models with (#179).
func (h *DashboardHandler) writeConnectionModels(w http.ResponseWriter, r *http.Request, id string) {
	// A 401 this handler writes is never the dashboard's own session expiry —
	// the auth middleware answers that before this handler runs. It is an
	// upstream provider rejecting the connection's credential (mirrored by the
	// branches below) or a local guard for a credential-less connection. The
	// SPA's API client reads any 401 as "session died" and navigates to the
	// login screen, and after the re-login it lands on the endpoint tab, so an
	// expired provider token silently threw the operator off the provider page
	// instead of showing the fetch failure. Serve it as a gateway error; the
	// body still names the upstream status for the operator.
	w = &modelsNotSessionError{ResponseWriter: w}

	conn, err := h.Repo.GetProviderConnectionByID(id)
	if err != nil || conn == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "connection not found")
		return
	}
	var connData struct {
		APIKey               string         `json:"apiKey"`
		AccessToken          string         `json:"accessToken"`
		RefreshToken         string         `json:"refreshToken"`
		ProviderSpecificData map[string]any `json:"providerSpecificData"`
	}
	if conn.Data != "" {
		_ = json.Unmarshal([]byte(conn.Data), &connData)
	}
	// The Zed catalogue branch reads the same fields through a named type.
	zedData := &zedConnectionData{
		APIKey:               connData.APIKey,
		AccessToken:          connData.AccessToken,
		ProviderSpecificData: connData.ProviderSpecificData,
	}

	type modelItem struct {
		ID           string          `json:"id"`
		Name         string          `json:"name"`
		Capabilities map[string]bool `json:"capabilities,omitempty"`
	}

	if conn.Provider == "antigravity" {
		token := connData.AccessToken
		if token == "" {
			token = connData.APIKey
		}
		if token == "" {
			handlerutil.WriteJSONError(w, http.StatusUnauthorized, "no valid token found")
			return
		}
		projectID := "antigravity"
		if connData.ProviderSpecificData != nil {
			if p, ok := connData.ProviderSpecificData["projectId"].(string); ok && p != "" {
				projectID = p
			}
		}
		reqPayload, _ := json.Marshal(map[string]any{"project": projectID})
		headers := map[string]string{
			"Content-Type":  "application/json",
			"Authorization": "Bearer " + token,
			"User-Agent":    providers.AntigravityCLIUserAgent,
		}
		status, body, err := validateProbeDo(r.Context(), http.MethodPost, "https://daily-cloudcode-pa.googleapis.com/v1internal:fetchAvailableModels", headers, reqPayload)
		if err != nil {
			statusCode, _, errMsg := ClassifyUpstreamNetworkError(err)
			handlerutil.WriteJSONError(w, statusCode, "failed to fetch antigravity models: "+errMsg)
			return
		}
		if status != http.StatusOK {
			handlerutil.WriteJSONError(w, status, fmt.Sprintf("failed to fetch models: %d", status))
			return
		}
		var agResp struct {
			Models map[string]struct {
				DisplayName      string `json:"displayName"`
				SupportsImages   bool   `json:"supportsImages"`
				SupportsThinking bool   `json:"supportsThinking"`
				IsInternal       bool   `json:"isInternal"`
			} `json:"models"`
		}
		if err := json.Unmarshal(body, &agResp); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadGateway, "invalid JSON from antigravity models")
			return
		}
		var modelsList []modelItem
		for k, m := range agResp.Models {
			// One filter for the picker and the quota panel: the old inline
			// check (IsInternal || chat_/tab_ prefix) let through image, TTS
			// and retired surfaces the backend still advertises, so the
			// picker offered models that answer 400/404.
			if !providers.IsDiscoverableAntigravityModel(k) {
				continue
			}
			displayName := m.DisplayName
			if displayName == "" {
				displayName = k
			}
			modelsList = append(modelsList, modelItem{
				ID:   k,
				Name: displayName,
				Capabilities: map[string]bool{
					"vision":    m.SupportsImages,
					"reasoning": m.SupportsThinking,
				},
			})
		}
		sort.Slice(modelsList, func(i, j int) bool {
			return modelsList[i].ID < modelsList[j].ID
		})
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       modelsList,
		})
		return
	}

	if conn.Provider == "gemini-cli" {
		token := connData.AccessToken
		if token == "" {
			token = connData.APIKey
		}
		if token == "" {
			handlerutil.WriteJSONError(w, http.StatusUnauthorized, "no valid token found")
			return
		}
		projectID := ""
		if connData.ProviderSpecificData != nil {
			if p, ok := connData.ProviderSpecificData["projectId"].(string); ok && p != "" {
				projectID = p
			}
		}
		reqPayload, _ := json.Marshal(map[string]any{"project": projectID})
		headers := map[string]string{
			"Content-Type":  "application/json",
			"Authorization": "Bearer " + token,
		}
		status, body, err := validateProbeDo(r.Context(), http.MethodPost, "https://cloudcode-pa.googleapis.com/v1internal:fetchAvailableModels", headers, reqPayload)
		if err != nil {
			statusCode, _, errMsg := ClassifyUpstreamNetworkError(err)
			handlerutil.WriteJSONError(w, statusCode, "failed to fetch gemini-cli models: "+errMsg)
			return
		}
		if status != http.StatusOK {
			handlerutil.WriteJSONError(w, status, fmt.Sprintf("failed to fetch models: %d", status))
			return
		}
		var resp struct {
			Models map[string]struct {
				DisplayName      string `json:"displayName"`
				SupportsImages   bool   `json:"supportsImages"`
				SupportsThinking bool   `json:"supportsThinking"`
				IsInternal       bool   `json:"isInternal"`
			} `json:"models"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadGateway, "invalid JSON from gemini-cli models")
			return
		}
		var modelsList []modelItem
		for k, m := range resp.Models {
			if m.IsInternal || strings.HasPrefix(k, "chat_") || strings.HasPrefix(k, "tab_") {
				continue
			}
			displayName := m.DisplayName
			if displayName == "" {
				displayName = k
			}
			modelsList = append(modelsList, modelItem{
				ID:   k,
				Name: displayName,
				Capabilities: map[string]bool{
					"vision":    m.SupportsImages,
					"reasoning": m.SupportsThinking,
				},
			})
		}
		sort.Slice(modelsList, func(i, j int) bool {
			return modelsList[i].ID < modelsList[j].ID
		})
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       modelsList,
		})
		return
	}

	// Cline / ClinePass. The full catalogue is published at /api/v1/models; the
	// subscription namespace lives only on the recommended feed, so the two are
	// resolved separately and kept disjoint — advertising a cline-pass/* id on the
	// free connection gets a 403 ENTITLEMENT_ERROR. Both take the 9Router identity
	// headers plus the WorkOS bearer for OAuth connections.
	if isClineFamily(conn.Provider) {
		token := connData.AccessToken
		if token == "" {
			token = connData.APIKey
		}
		if token == "" {
			handlerutil.WriteJSONError(w, http.StatusUnauthorized, "no valid token found")
			return
		}
		// OAuth connections present the 9Router identity plus the WorkOS bearer
		// (upstream buildModelListHeaders); API-key connections send only
		// Accept + Authorization.
		var headers map[string]string
		if connData.AccessToken != "" {
			headers = providers.ClineIdentityHeaders(updater.CurrentVersion, map[string]string{"Accept": "application/json"})
		} else {
			headers = map[string]string{"Accept": "application/json"}
		}
		headers["Authorization"] = "Bearer " + clineAuthHeader(token)
		isPass := isClinePassProvider(conn.Provider)
		url := clineModelsURL
		if isPass {
			url = clineRecommendedModelsURL
		}
		status, body, err := validateProbeDo(r.Context(), http.MethodGet, url, headers, nil)
		if err != nil {
			statusCode, _, errMsg := ClassifyUpstreamNetworkError(err)
			handlerutil.WriteJSONError(w, statusCode, "failed to fetch cline models: "+errMsg)
			return
		}
		if status != http.StatusOK {
			handlerutil.WriteJSONError(w, status, fmt.Sprintf("failed to fetch models: %d", status))
			return
		}
		var models []any
		if isPass {
			// The subscription namespace is only published on the recommended feed,
			// under its own key. Reading Data/Models here would find nothing.
			var rec struct {
				ClinePass []any `json:"clinePass"`
			}
			_ = json.Unmarshal(body, &rec)
			models = rec.ClinePass
		} else {
			var cat struct {
				Data   []any `json:"data"`
				Models []any `json:"models"`
			}
			_ = json.Unmarshal(body, &cat)
			models = cat.Data
			if len(models) == 0 {
				models = cat.Models
			}
			models = filterClineNamespace(models, false)
		}
		if !isPass {
			// The free tier is published on a separate feed: the catalogue carries no
			// cline-free/* ids at all. The feed is additive and a dead feed must never
			// take the catalogue down with it, so ids already present win.
			models = mergeClineFreeTier(models, clineFreeTierModels(r.Context()))
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       withModelCapabilities(conn.Provider, models),
		})
		return
	}

	// GitHub Copilot's catalogue is entitlement-shaped: each entry carries a
	// capabilities block and a policy block, and the account's rights are
	// expressed through them rather than through the id. Filtering on the id
	// alone advertises models the account is not entitled to, which then fail
	// upstream with 400.
	if isGitHubProvider(conn.Provider) {
		copilotModels, err := fetchCopilotCatalogModels(r.Context(), conn.Data)
		if err != nil {
			status := http.StatusBadGateway
			var usErr *upstreamStatusError
			if errors.As(err, &usErr) && usErr.Status != 0 {
				status = usErr.Status
			}
			handlerutil.WriteJSONError(w, status, "failed to fetch Copilot models: "+err.Error())
			return
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       withModelCapabilities(conn.Provider, copilotModels),
		})
		return
	}
	// CodeBuddy (both variants) and WorkBuddy expose no /models route at all —
	// probed live, every candidate path answers 404 — so the generic branch
	// reported "does not support models listing" and the dashboard's fetch
	// button was dead. The catalogue lives in the Go registry
	// (providers.ProviderModels), which is the same list the chat router serves,
	// so Import offers exactly what a request can reach.
	//
	// WorkBuddy is a separate service with its own smaller catalogue and must not
	// inherit the CodeBuddy list: ids CodeBuddy still serves are rejected by
	// WorkBuddy, and importing them seeds models that fail on first use.
	if isCodebuddyFamily(conn.Provider) {
		ids := codebuddyCatalogModels(conn.Provider)
		items := make([]map[string]any, 0, len(ids))
		for _, id := range ids {
			items = append(items, map[string]any{"id": id, "name": id})
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       withModelCapabilities(conn.Provider, items),
			"warning":      "CodeBuddy exposes no /models endpoint — using the built-in catalogue.",
		})
		return
	}
	// Cline / ClinePass publish live catalogues on their own host rather than a
	// plain /models URL, and the two namespaces are disjoint, so the branch
	// resolves which connection it is before fetching.
	if isClineFamily(conn.Provider) {
		items, warning, ferr := fetchClineModels(r.Context(), conn.Provider, conn.Data, clineCatalogTimeout)
		if ferr != nil {
			handlerutil.WriteJSONError(w, http.StatusBadGateway, "failed to fetch Cline models: "+ferr.Error())
			return
		}
		payload := map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       withModelCapabilities(conn.Provider, items),
		}
		if warning != "" {
			payload["warning"] = warning
		}
		handlerutil.WriteJSON(w, http.StatusOK, payload)
		return
	}
	// Qoder's catalogue lives behind a COSY-signed gateway endpoint rather than
	// a plain /models URL, so it needs its own branch.
	if conn.Provider == "qoder" || conn.Provider == "qoder-cn" || conn.Provider == "qoder-team" {
		token := connData.APIKey
		if token == "" {
			token = connData.AccessToken
		}
		qoderModels, err := fetchQoderCatalogModels(r.Context(), conn.Provider, token, connData.ProviderSpecificData)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadGateway, "failed to fetch Qoder models: "+err.Error())
			return
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       withModelCapabilities(conn.Provider, qoderModels),
		})
		return
	}

	// Zed's catalogue is behind a two-layer auth: the account token is traded
	// for a short-lived LLM token first, so it needs its own branch rather
	// than the plain bearer /models fetch.
	if conn.Provider == "zed" {
		zedModels, err := fetchZedCatalogModels(r.Context(), conn, zedData)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadGateway, "failed to fetch Zed models: "+err.Error())
			return
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       withModelCapabilities(conn.Provider, zedModels),
		})
		return
	}

	// OpenAI-compatible aggregators with a live /v1/models catalogue. The
	// connection's key is the only credential these need.
	if listURL := providers.ModelsListURL(conn.Provider); listURL != "" {
		token := connData.APIKey
		if token == "" {
			token = connData.AccessToken
		}
		if token == "" {
			handlerutil.WriteJSONError(w, http.StatusUnauthorized, "no API key configured")
			return
		}
		headers := map[string]string{"Authorization": "Bearer " + token}
		for k, v := range providers.ModelsListHeaders(conn.Provider) {
			headers[k] = v
		}
		status, body, err := validateProbeDo(r.Context(), http.MethodGet, listURL, headers, nil)
		if err != nil {
			statusCode, _, errMsg := ClassifyUpstreamNetworkError(err)
			handlerutil.WriteJSONError(w, statusCode, "failed to fetch models: "+errMsg)
			return
		}
		if status != http.StatusOK {
			handlerutil.WriteJSONError(w, status, fmt.Sprintf("failed to fetch models: %d", status))
			return
		}
		var listResp struct {
			Data   []any `json:"data"`
			Models []any `json:"models"`
		}
		_ = json.Unmarshal(body, &listResp)
		items := listResp.Data
		if len(items) == 0 {
			items = listResp.Models
		}
		if conn.Provider == "nous" {
			handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
				"provider":     conn.Provider,
				"connectionId": conn.ID,
				"models":       providers.NormalizeRoutedNousModels(items),
			})
			return
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       withModelCapabilities(conn.Provider, items),
		})
		return
	}

	// Free-pi's catalogue lives at GET /client-version (unauthenticated,
	// account-independent) rather than the standard /v1/models shape. The models
	// array's `id` is the value a request must send as `model`.
	if conn.Provider == providers.FreePiProviderID {
		cv, err := freePiFetchModelsFromClientVersion(r.Context(), connData.APIKey, connData.ProviderSpecificData)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       cv,
		})
		return
	}

	if conn.Provider == "claude" {
		token := connData.AccessToken
		if token == "" {
			token = connData.APIKey
		}
		if token == "" {
			handlerutil.WriteJSONError(w, http.StatusUnauthorized, "no valid token found")
			return
		}
		headers := map[string]string{
			"Authorization":     "Bearer " + token,
			"Anthropic-Version": "2023-06-01",
			"Anthropic-Beta":    "oauth-2025-04-20",
			"Content-Type":      "application/json",
		}
		status, body, err := validateProbeDo(r.Context(), http.MethodGet, "https://api.anthropic.com/v1/models?limit=1000", headers, nil)
		if err != nil {
			statusCode, _, errMsg := ClassifyUpstreamNetworkError(err)
			handlerutil.WriteJSONError(w, statusCode, "failed to fetch models: "+errMsg)
			return
		}
		if status != http.StatusOK {
			handlerutil.WriteJSONError(w, status, fmt.Sprintf("failed to fetch models: %d", status))
			return
		}
		var listResp struct {
			Data []struct {
				ID          string `json:"id"`
				DisplayName string `json:"display_name"`
			} `json:"data"`
		}
		_ = json.Unmarshal(body, &listResp)
		items := make([]map[string]any, 0, len(listResp.Data))
		for _, m := range listResp.Data {
			name := m.DisplayName
			if name == "" {
				name = m.ID
			}
			items = append(items, map[string]any{
				"id":   m.ID,
				"name": name,
			})
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       withModelCapabilities(conn.Provider, items),
		})
		return
	}

	if conn.Provider == "anthropic" {
		token := connData.APIKey
		if token == "" {
			token = connData.AccessToken
		}
		if token == "" {
			handlerutil.WriteJSONError(w, http.StatusUnauthorized, "no API key configured")
			return
		}
		headers := map[string]string{
			"x-api-key":         token,
			"Anthropic-Version": "2023-06-01",
			"Content-Type":      "application/json",
		}
		status, body, err := validateProbeDo(r.Context(), http.MethodGet, "https://api.anthropic.com/v1/models", headers, nil)
		if err != nil {
			statusCode, _, errMsg := ClassifyUpstreamNetworkError(err)
			handlerutil.WriteJSONError(w, statusCode, "failed to fetch models: "+errMsg)
			return
		}
		if status != http.StatusOK {
			handlerutil.WriteJSONError(w, status, fmt.Sprintf("failed to fetch models: %d", status))
			return
		}
		var listResp struct {
			Data []struct {
				ID          string `json:"id"`
				DisplayName string `json:"display_name"`
			} `json:"data"`
		}
		_ = json.Unmarshal(body, &listResp)
		items := make([]map[string]any, 0, len(listResp.Data))
		for _, m := range listResp.Data {
			name := m.DisplayName
			if name == "" {
				name = m.ID
			}
			items = append(items, map[string]any{
				"id":   m.ID,
				"name": name,
			})
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"provider":     conn.Provider,
			"connectionId": conn.ID,
			"models":       withModelCapabilities(conn.Provider, items),
		})
		return
	}

	isOpenAI := strings.HasPrefix(conn.Provider, "openai-compatible-")
	isAnthropic := strings.HasPrefix(conn.Provider, "anthropic-compatible-")
	if !isOpenAI && !isAnthropic {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "provider "+conn.Provider+" does not support models listing")
		return
	}
	baseURL := ""
	if connData.ProviderSpecificData != nil {
		if v, ok := connData.ProviderSpecificData["baseUrl"].(string); ok {
			baseURL = strings.TrimSpace(v)
		}
	}
	if baseURL == "" {
		if _, nodeData, nerr := h.Repo.GetProviderNodeByID(conn.Provider); nerr == nil && nodeData != nil {
			baseURL = strings.TrimSpace(nodeData.BaseURL)
		}
	}
	if baseURL == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "no base URL configured for OpenAI compatible provider")
		return
	}
	baseURL = strings.TrimSuffix(baseURL, "/")
	headers := map[string]string{"Content-Type": "application/json"}
	// The OpenAI-compatible branch asks the same question the chat path asks:
	// where is this node's `/models` route? It is derived from the completed
	// chat route so both agree, including a bare host that gains `/v1`.
	var listURL string
	if isAnthropic {
		baseURL = strings.TrimSuffix(baseURL, "/messages")
		listURL = baseURL + "/models"
		headers["x-api-key"] = connData.APIKey
		headers["anthropic-version"] = "2023-06-01"
		headers["Authorization"] = "Bearer " + connData.APIKey
	} else {
		headers["Authorization"] = "Bearer " + connData.APIKey
		listURL = chat.CompatibleNodeModelsURL(baseURL)
	}
	status, body, err := validateProbeDo(r.Context(), http.MethodGet, listURL, headers, nil)
	if err != nil {
		statusCode, _, errMsg := ClassifyUpstreamNetworkError(err)
		handlerutil.WriteJSONError(w, statusCode, "failed to fetch models: "+errMsg)
		return
	}
	if status != http.StatusOK {
		handlerutil.WriteJSONError(w, status, "failed to fetch models: "+http.StatusText(status))
		return
	}
	var parsed struct {
		Data   []any `json:"data"`
		Models []any `json:"models"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadGateway, "invalid models response")
		return
	}
	models := parsed.Data
	if models == nil {
		models = parsed.Models
	}
	if models == nil {
		models = []any{}
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"provider":     conn.Provider,
		"connectionId": conn.ID,
		"models":       models,
	})
}

// modelsNotSessionError rewrites a 401 written by the models branches into a
// 502 so the SPA's API client does not read an upstream provider rejection as
// an expired dashboard session. See writeConnectionModels.
type modelsNotSessionError struct {
	http.ResponseWriter
}

func (m *modelsNotSessionError) WriteHeader(code int) {
	if code == http.StatusUnauthorized {
		code = http.StatusBadGateway
	}
	m.ResponseWriter.WriteHeader(code)
}

// clineFreeTierEndpoint publishes Cline's free tier. The main /api/v1/models
// catalogue carries no `cline-free/*` ids, so the tier has to come from here.
// Upstream: open-sse/services/clinepassModels.js (v0.5.91).
const clineFreeTierEndpoint = "https://api.cline.bot/api/v1/ai/cline/recommended-models"

// clineFreeTierModels returns the recommended-models feed's free[] tier, or nil
// on any failure — the tier is additive, so a dead feed must not break the
// catalogue the caller already has.
func clineFreeTierModels(ctx context.Context) []any {
	status, body, err := validateProbeDo(
		ctx, http.MethodGet, clineFreeTierEndpoint,
		map[string]string{"Accept": "application/json"}, nil,
	)
	if err != nil || status != http.StatusOK {
		return nil
	}
	var feed struct {
		Free []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"free"`
	}
	if err := json.Unmarshal(body, &feed); err != nil {
		return nil
	}
	out := make([]any, 0, len(feed.Free))
	for _, m := range feed.Free {
		if strings.TrimSpace(m.ID) == "" {
			continue
		}
		name := m.Name
		if name == "" {
			name = m.ID
		}
		out = append(out, map[string]any{"id": m.ID, "name": name})
	}
	return out
}

// mergeClineFreeTier appends the free-tier entries the catalogue is missing.
// First writer wins on a shared id, so anything the two sources agree on keeps
// the catalogue's own entry.
func mergeClineFreeTier(catalogue, free []any) []any {
	if len(free) == 0 {
		return catalogue
	}
	present := make(map[string]bool, len(catalogue))
	for _, m := range catalogue {
		if mm, ok := m.(map[string]any); ok {
			if id, ok := mm["id"].(string); ok {
				present[id] = true
			}
		}
	}
	for _, m := range free {
		mm, _ := m.(map[string]any)
		id, _ := mm["id"].(string)
		if !present[id] {
			catalogue = append(catalogue, m)
		}
	}
	return catalogue
}
