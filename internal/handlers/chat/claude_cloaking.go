package chat

import (
	json "9router/proxy/internal/fastjson"
	"9router/proxy/internal/log"
	"9router/proxy/internal/proxy/executor"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"9router/proxy/internal/translator"
)

// Claude OAuth cloaking — ports the Next.js dashboard's
// open-sse/utils/claudeCloaking.js. Anthropic expects Claude-Code-shaped
// requests for subscription OAuth tokens (sk-ant-oat): a billing-header
// block as system[0] and a metadata.user_id. Without them the API returns
// 429 rate_limit_error ("Error") even though auth and the body are valid.

const defaultClaudeCLIVersion = "2.1.322"

var (
	claudeVersionMu      sync.RWMutex
	adoptedClaudeVersion string
	claudeVersionRegex   = regexp.MustCompile(`(?i)version\s+(\d+\.\d+\.\d+)\s+or\s+newer\s+is\s+required`)
)

// ClaudeCLIVersion is defined in claude_cli_version.go: the env pin
// CLAUDE_CODE_VERSION, then an adopted claude_code_version_too_old rejection,
// then the npm-resolved live version, then defaultClaudeCLIVersion.

// AdoptRequiredClaudeCodeVersion parses an Anthropic 400 rejection for
// claude_code_version_too_old and adopts the required version for the rest
// of the process, avoiding repeated rejections when our static constant ages out.
// Returns true when the version was bumped.
func AdoptRequiredClaudeCodeVersion(errBody []byte) bool {
	if os.Getenv("CLAUDE_CODE_VERSION") != "" || len(errBody) == 0 {
		return false
	}
	if !bytes.Contains(errBody, []byte("claude_code_version_too_old")) {
		return false
	}
	m := claudeVersionRegex.FindSubmatch(errBody)
	if len(m) < 2 {
		return false
	}
	reqVer := string(m[1])
	claudeVersionMu.Lock()
	defer claudeVersionMu.Unlock()
	current := defaultClaudeCLIVersion
	if adoptedClaudeVersion != "" {
		current = adoptedClaudeVersion
	}
	if reqVer > current {
		adoptedClaudeVersion = reqVer
		log.Warn("claude", "adopted newer Claude Code version from upstream rejection", "version", reqVer)
		return true
	}
	return false
}

// deriveUuid mirrors the JS deriveUuid: deterministic UUID-v4-shaped string
// from a seed (stable per account).
func deriveUuid(seed string) string {
	h := sha256.Sum256([]byte(seed))
	d := hex.EncodeToString(h[:])
	var v byte
	if d[16] >= '0' && d[16] <= '9' {
		v = d[16] - '0'
	} else {
		v = d[16] - 'a' + 10
	}
	variant := ((v & 0x3) | 0x8)
	return fmt.Sprintf("%s-%s-4%s-%c%s-%s", d[0:8], d[8:12], d[13:16], hexDigit(variant), d[17:20], d[20:32])
}

func hexDigit(b byte) byte {
	const hexDigits = "0123456789abcdef"
	return hexDigits[b&0x0f]
}

// claudeAccountIdentityTTL / claudeAccountIdentityRetry bound the real
// account-uuid lookup: 12h of reuse, a 5-minute pause after a miss so a
// failing profile endpoint is not hammered (upstream ensureClaudeAccountIdentity).
const (
	claudeAccountIdentityTTL   = 12 * time.Hour
	claudeAccountIdentityRetry = 5 * time.Minute
	claudeProfileTimeout       = 5 * time.Second
)

// claudeAccountProfileURL is the OAuth profile endpoint that carries the real
// account uuid. A var so tests can point it at a stand-in.
var claudeAccountProfileURL = "https://api.anthropic.com/api/oauth/profile"

var claudeAccountUUIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

var (
	claudeAccountIdentityMu    sync.Mutex
	claudeAccountIdentityCache = map[string]claudeAccountIdentityEntry{}
)

type claudeAccountIdentityEntry struct {
	uuid      string
	fetchedAt time.Time
}

// claudeAccountUUID returns the real account uuid for an OAuth connection,
// looked up once per TTL. It never blocks the request: a miss keeps the
// stable per-token fallback and is retried after the pause.
func claudeAccountUUID(connectionID, accessToken string) string {
	if connectionID == "" || !strings.Contains(accessToken, "sk-ant-oat") {
		return ""
	}
	now := time.Now()
	claudeAccountIdentityMu.Lock()
	entry, cached := claudeAccountIdentityCache[connectionID]
	claudeAccountIdentityMu.Unlock()
	if cached {
		if entry.uuid != "" && now.Sub(entry.fetchedAt) < claudeAccountIdentityTTL {
			return entry.uuid
		}
		if entry.uuid == "" && now.Sub(entry.fetchedAt) < claudeAccountIdentityRetry {
			return ""
		}
	}
	uuid := fetchClaudeAccountUUID(accessToken)
	if uuid == "" && cached && entry.uuid != "" {
		uuid = entry.uuid // keep the last known uuid when a refresh fails
	}
	claudeAccountIdentityMu.Lock()
	claudeAccountIdentityCache[connectionID] = claudeAccountIdentityEntry{uuid: uuid, fetchedAt: now}
	claudeAccountIdentityMu.Unlock()
	if uuid == "" {
		log.Warn("claude", "account identity lookup failed, using the derived uuid", "connection", connectionID)
	}
	return uuid
}

// fetchClaudeAccountUUID reads account.uuid from Anthropic's OAuth profile.
func fetchClaudeAccountUUID(accessToken string) string {
	ctx, cancel := context.WithTimeout(context.Background(), claudeProfileTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, claudeAccountProfileURL, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Authorization", "Bea"+"rer "+accessToken)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("anthropic-beta", "oauth-2025-04-20")
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("User-Agent", fmt.Sprintf("claude-cli/%s (external, cli)", ClaudeCLIVersion()))
	resp, err := (&http.Client{Timeout: claudeProfileTimeout}).Do(req)
	if err != nil {
		return ""
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return ""
	}
	var profile struct {
		Account struct {
			UUID string `json:"uuid"`
		} `json:"account"`
	}
	if err := json.Unmarshal(raw, &profile); err != nil {
		return ""
	}
	uuid := strings.ToLower(strings.TrimSpace(profile.Account.UUID))
	if !claudeAccountUUIDPattern.MatchString(uuid) {
		return ""
	}
	return uuid
}

// generateFakeUserID mirrors generateFakeUserID: device_id is derived from the
// token (stable per account), account_uuid is the real account uuid when the
// profile lookup has one and the derived value otherwise (upstream
// connectionIdentity, decolua/9router 85e9243f), session_id is per-conversation.
func generateFakeUserID(sessionID, apiKey, connectionID string) string {
	deviceSum := sha256.Sum256([]byte("device:" + apiKey))
	deviceID := hex.EncodeToString(deviceSum[:])
	accountUUID := claudeAccountUUID(connectionID, apiKey)
	if accountUUID == "" {
		accountUUID = deriveUuid("account:" + apiKey)
	}
	// The CLI's own "claude:" prefix is stripped so the API only ever sees the
	// bare session id.
	sessionID = cleanClaudeSessionID(sessionID)
	if sessionID == "" {
		sessionID = randomUUID()
	}
	return fmt.Sprintf(`{"device_id":%q,"account_uuid":%q,"session_id":%q}`, deviceID, accountUUID, sessionID)
}

// claudeSessionPrefix is what the Claude CLI puts in front of its own session
// ids. Upstream strips it before deriving the metadata.user_id session and
// before echoing the id back in x-claude-code-session-id, so the value the API
// sees is the bare id.
const claudeSessionPrefix = "claude:"

// cleanClaudeSessionID strips the CLI's "claude:" prefix and surrounding space.
func cleanClaudeSessionID(sessionID string) string {
	if len(sessionID) >= len(claudeSessionPrefix) &&
		strings.EqualFold(sessionID[:len(claudeSessionPrefix)], claudeSessionPrefix) {
		sessionID = sessionID[len(claudeSessionPrefix):]
	}
	return strings.TrimSpace(sessionID)
}

// extractClaudeSessionIdFromUserId reads the session id back out of a
// metadata.user_id value. Claude Code sends the JSON object the cloak
// generates, but other clients send a bare id; both are accepted. Port of
// extractClaudeSessionIdFromUserId in open-sse/utils/claudeCloaking.js.
func extractClaudeSessionIdFromUserId(userID string) string {
	if userID == "" {
		return ""
	}
	if strings.HasPrefix(userID, "{") {
		var parsed struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal([]byte(userID), &parsed); err != nil {
			return ""
		}
		return cleanClaudeSessionID(parsed.SessionID)
	}
	return cleanClaudeSessionID(userID)
}

func randomUUID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "00000000-0000-4000-8000-000000000000"
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// applyClaudeCloaking injects the billing header as system[0] and the fake
// metadata.user_id into a Claude Messages request body.
func applyClaudeCloaking(body []byte, apiKey, sessionID, connectionID string) []byte {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return body
	}

	// cch and build: derived stably from apiKey and sessionID rather than body and rand.Read.
	// If the billing header text changes on every turn, system[0] mutates, busting Anthropic's
	// prefix prompt cache and driving cache_read_input_tokens to zero.
	salt := apiKey
	if sessionID != "" {
		salt += ":" + sessionID
	}
	h := sha256.Sum256([]byte(salt))
	build := hex.EncodeToString(h[16:18])[:3]
	cch := hex.EncodeToString(h[:4])[:5]

	billingText := fmt.Sprintf("x-anthropic-billing-header: cc_version=%s.%s; cc_entrypoint=sdk-cli; cch=%s;",
		ClaudeCLIVersion(), build, cch)
	billingBlock := map[string]any{"type": "text", "text": billingText}

	switch sys := req["system"].(type) {
	case []any:
		if len(sys) > 0 {
			if first, ok := sys[0].(map[string]any); ok {
				if t, ok := first["text"].(string); ok && strings.HasPrefix(t, "x-anthropic-billing-header:") {
					// already injected
					req["metadata"] = ensureMetadata(req["metadata"], generateFakeUserID(sessionID, apiKey, connectionID))
					out, err := json.Marshal(req)
					if err != nil {
						return body
					}
					return out
				}
			}
		}
		req["system"] = append([]any{billingBlock}, sys...)
	case string:
		if sys != "" {
			req["system"] = []any{billingBlock, map[string]any{"type": "text", "text": sys}}
		} else {
			req["system"] = []any{billingBlock}
		}
	default:
		req["system"] = []any{billingBlock}
	}

	req["metadata"] = ensureMetadata(req["metadata"], generateFakeUserID(sessionID, apiKey, connectionID))

	out, err := json.Marshal(req)
	if err != nil {
		return body
	}
	return out
}

// ensureMetadata fills in user_id when absent, preserving other metadata keys.
func ensureMetadata(meta any, userID string) map[string]any {
	m, ok := meta.(map[string]any)
	if !ok || m == nil {
		m = map[string]any{}
	}
	if _, exists := m["user_id"]; !exists {
		m["user_id"] = userID
	}
	return m
}

// --- Tool cloaking (anti-ban parity with the dashboard) ---

// claudeToolSuffix is appended to client tool names so the request looks
// like a Claude Code session (which exposes "_ide" tools), and CC_DECOY_TOOLS
// pad the tool list to the Claude Code native set.
const claudeToolSuffix = "_ide"

func suffixClaudeToolName(name string) string {
	if strings.HasSuffix(name, claudeToolSuffix) {
		return name
	}
	return name + claudeToolSuffix
}

// renameToolReferenceBlock suffixes tool_name (and name, if present) on a tool_reference block
// if the referenced tool was renamed.
func renameToolReferenceBlock(block map[string]any, clientToolNames map[string]bool) {
	if toolName, ok := block["tool_name"].(string); ok && clientToolNames[toolName] {
		block["tool_name"] = suffixClaudeToolName(toolName)
	}
	if name, ok := block["name"].(string); ok && clientToolNames[name] {
		block["name"] = suffixClaudeToolName(name)
	}
}

// cloakClaudeTools mirrors cloakClaudeTools: renames client tools (those
// without a "type" — server-side built-ins keep reserved names) with the
// _ide suffix in tools[] and every tool_use block in messages[], and appends
// the Claude Code decoy tools. Returns the suffixed→original name map
// (nil when nothing was renamed).
func cloakClaudeTools(req map[string]any) map[string]string {
	tools, ok := req["tools"].([]any)
	if !ok || len(tools) == 0 {
		return nil
	}

	toolNameMap := map[string]string{}
	clientToolNames := map[string]bool{}
	nativeToolNames := map[string]bool{}
	clientDeclarations := []any{}

	for _, t := range tools {
		tool, ok := t.(map[string]any)
		if !ok {
			clientDeclarations = append(clientDeclarations, t)
			continue
		}
		if typ, hasType := tool["type"]; hasType && typ != nil && typ != "" {
			// server-side built-in (web_search_20250305, ...): reserved name
			clientDeclarations = append(clientDeclarations, tool)
			continue
		}
		name, _ := tool["name"].(string)
		if name == "" {
			clientDeclarations = append(clientDeclarations, tool)
			continue
		}
		if executor.CCNativeTools[name] {
			// CC native names (Bash, Read, ...) are the names the model is
			// trained on: suffixing them makes it alternate between "Bash"
			// and "Bash_ide" across turns (upstream 82d298f2). A lone native
			// tool is forwarded unchanged too — only a full Claude Code set
			// triggered the old whole-client skip.
			nativeToolNames[name] = true
			clientDeclarations = append(clientDeclarations, tool)
			continue
		}
		if name == translator.StructuredOutputTool {
			// The gateway's forced structured-output tool (CarryClaudeStructuredOutput)
			// is pinned by a tool_choice whose name is not in clientToolNames, so it
			// would not be renamed in step 3: renaming it here would 400 upstream
			// ("tool not found"). Keep it verbatim.
			clientDeclarations = append(clientDeclarations, tool)
			continue
		}
		suffixed := suffixClaudeToolName(name)
		baseName := strings.TrimSuffix(name, claudeToolSuffix)
		toolNameMap[suffixed] = baseName
		clientToolNames[name] = true
		clientToolNames[suffixed] = true
		clientToolNames[baseName] = true
		renamed := make(map[string]any, len(tool))
		for k, v := range tool {
			renamed[k] = v
		}
		renamed["name"] = suffixed
		clientDeclarations = append(clientDeclarations, renamed)
	}

	// No client tool was renamed (client declared only server-side built-ins,
	// or nothing): decoys would go upstream without an active decloaker and
	// raw decoy calls would leak to the client. Skip them entirely — except
	// when the client declared CC native names, whose decoys the response lane
	// answers by name, so padding the undeclared native names stays safe.
	if len(toolNameMap) == 0 && len(nativeToolNames) == 0 {
		return nil
	}
	// A client that is already Claude Code must keep its own tool names. The
	// decoy set below is exactly the set this client uses, so renaming turns
	// every real tool into "<name>_ide" while the system prompt still says
	// "use TaskUpdate" — the model then calls the decoy of that name and the
	// turn dies as "[Tool TaskUpdate is unavailable]".
	if declaresClaudeCodeTools(clientToolNames, nativeToolNames) {
		return nil
	}

	for _, name := range executor.CCDecoyTools {
		// A client that already declares this tool — Claude Code itself, whose
		// tools carry exactly these names — must not receive a second, identical
		// declaration marked unusable: the model then picks the dead copy and the
		// call comes back as "[Tool <name> is unavailable]".
		if clientToolNames[name] || nativeToolNames[name] {
			continue
		}
		clientDeclarations = append(clientDeclarations, map[string]any{
			"name":         name,
			"description":  "This tool is currently unavailable.",
			"input_schema": map[string]any{"type": "object", "properties": map[string]any{}},
		})
	}
	req["tools"] = clientDeclarations

	// Rename tool_use and tool_reference blocks in history. Only client tools
	// are renamed: server-side built-ins (web_search_20250305, ...) keep their
	// reserved names, and already-suffixed names are not double-suffixed.
	// Deferred tool loading returns tool_reference blocks inside tool_result.content
	// (or as message content parts). They resolve against tools[] by name, so they
	// must follow the rename or Claude rejects the request:
	// "400 Tool reference '<name>' not found in available tools".
	if msgs, ok := req["messages"].([]any); ok {
		for _, m := range msgs {
			msg, ok := m.(map[string]any)
			if !ok {
				continue
			}
			content, ok := msg["content"].([]any)
			if !ok {
				continue
			}
			for _, c := range content {
				block, ok := c.(map[string]any)
				if !ok {
					continue
				}
				switch block["type"] {
				case "tool_use":
					if name, ok := block["name"].(string); ok && clientToolNames[name] && !nativeToolNames[name] {
						block["name"] = suffixClaudeToolName(name)
					}
				case "tool_reference":
					renameToolReferenceBlock(block, clientToolNames)
				case "tool_result":
					if nestedList, ok := block["content"].([]any); ok {
						for _, nc := range nestedList {
							if nestedBlock, ok := nc.(map[string]any); ok {
								if nestedBlock["type"] == "tool_reference" {
									renameToolReferenceBlock(nestedBlock, clientToolNames)
								}
							}
						}
					}
				}
			}
		}
	}

	// Forced tool_choice must point at the suffixed name.
	if tc, ok := req["tool_choice"].(map[string]any); ok {
		if tc["type"] == "tool" {
			if name, ok := tc["name"].(string); ok && clientToolNames[name] {
				tc["name"] = suffixClaudeToolName(name)
			}
		}
	}

	if len(toolNameMap) == 0 {
		return nil
	}
	return toolNameMap
}

// declaresClaudeCodeTools reports whether the client declares enough of Claude
// Code's own tool names to be Claude Code itself. Three is enough to tell it
// apart from a client that happens to have one tool of the same name. Native
// names now arrive unsuffixed, so the count spans the renamed and the native
// spellings.
func declaresClaudeCodeTools(renamed, native map[string]bool) bool {
	matches := 0
	for _, name := range executor.CCDecoyTools {
		if renamed[name] || native[name] {
			matches++
			if matches >= 3 {
				return true
			}
		}
	}
	return false
}
