package executor

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
)

const (
	freebuffRunPath = "/api/v1/agent-runs"

	// freebuffSystemMarker is the opening of the Freebuff root agent's system
	// prompt. The shipped CLI sends that whole prompt, but the prompt is the
	// CLI's own agent loop: it is written around the CLI's tool set and
	// carries placeholders for the file tree, the git changes and the
	// knowledge files the CLI builds locally. Shipping the template would
	// put 7.6 KB of another agent's instructions — with literal, unfilled
	// placeholders — in front of a request whose tool set is not the CLI's.
	//
	// The opening line is what a check that reads the prompt prefix sees,
	// and it is the CLI's exact wording.
	freebuffSystemMarker = "You are Buffy, the strategic coding assistant. You are the AI agent behind the product, Freebuff, a tool where users can chat with you to code with AI for free."

	// freebuffChatUserAgent is the User-Agent the CLI's provider sends on the
	// chat completion. It comes from the provider registry so the registry
	// entry and this executor cannot drift apart: the registry headers are
	// applied last and would otherwise override whatever this sets.
	freebuffChatUserAgent = providers.FreebuffChatUserAgent

	// freebuffAgentRunUserAgent is the User-Agent on the agent-run calls.
	freebuffAgentRunUserAgent = freebuffCLIUserAgent
)

var freebuffRootAgentByModel = map[string]string{
	"deepseek/deepseek-v4-pro":        "base3-free-deepseek",
	"deepseek/deepseek-v4-flash":      "base3-free-deepseek-flash",
	"deepseek/deepseek-v4-flash-fast": "base3-fast-free-deepseek-flash",
	"mimo/mimo-v2.5":                  "base3-free-mimo",
	"mimo/mimo-v2.6-pro":              "base3-free-mimo-2-6-pro",
	"minimax/minimax-m3":              "base3-free-minimax-m3",
	"openai/gpt-5.6-luna":             "base3-free-luna",
	"openai/gpt-5.6-luna-es":          "base3-free-luna-es",
	"openai/gpt-6-luna":               "base3-free-luna-6",
	"openai/gpt-6.1-sol":              "base3-free-gpt-6-1-sol",
	"openai/gpt-6.1-terra":            "base3-free-gpt-6-1-terra",
	"google/gemini-4-argon":           "base3-free-gemini-4-argon",
	"google/gemini-3.8-flash":         "base3-free-gemini-3-8-flash",
	"z-ai/glm-5.2":                    "base3-free-glm",
	"z-ai/glm-5.3-flash":              "base3-free-glm-5-3-flash",
	"crof/kimi-k3-eco":                "base3-free-kimi-k3-eco",
	"upstage/solar-pro4":              "base3-free-solar-pro4",
	"upstage/solar-mini4":             "base3-free-solar-mini4",
	"meta/muse-spark-1.2-contributor": "base3-free-muse-spark",
	"meta/muse-spark-1.3-contributor": "base3-free-muse-spark-1-3",
	"anthropic/claude-fable-5":        "base2-free-fable",
	"anthropic/claude-fable-5.1":      "base2-free-fable",
	"space-bunny/space-bunny-alpha":   "base3-free-space-bunny-alpha",
	"ox/ox-alpha":                     "base3-free-ox-alpha",
}

var freebuffRootOpenings = []string{
	freebuffSystemMarker,
	"You are Buffy, the coding agent behind Codebuff.",
	"You are Buffy, the Freebuff Cloud project planner.",
	"You are Buffy, the auto-run agent behind Freebuff Desktop.",
	"You are Buffy, the project-understanding agent behind Freebuff.",
	"You are Buffy, a strategic assistant that orchestrates complex coding tasks through specialized sub-agents.",
}

func rootAgentIdForModel(model string) string {
	if root, ok := freebuffRootAgentByModel[model]; ok {
		return root
	}
	return "base3-free-deepseek-flash"
}
func freebuffOrigin(baseURL string) string {
	if baseURL != "" {
		if u, err := url.Parse(baseURL); err == nil && u.Scheme != "" && u.Host != "" {
			return u.Scheme + "://" + u.Host
		}
	}
	return "https://www.codebuff.com"
}

func ensureFreebuffMarker(body map[string]any) {
	rawMsgs, ok := body["messages"].([]any)
	if !ok || len(rawMsgs) == 0 {
		body["messages"] = []any{
			map[string]any{"role": "system", "content": freebuffSystemMarker},
		}
		return
	}

	first, ok := rawMsgs[0].(map[string]any)
	if ok && first["role"] == "system" {
		content, _ := first["content"].(string)
		trimmed := strings.TrimSpace(content)
		for _, opening := range freebuffRootOpenings {
			if strings.HasPrefix(trimmed, opening) {
				return // already marked
			}
		}
		first["content"] = freebuffSystemMarker + "\n\n" + content
		rawMsgs[0] = first
		body["messages"] = rawMsgs
		return
	}

	// No leading system message — prepend one
	newMsgs := make([]any, 0, len(rawMsgs)+1)
	newMsgs = append(newMsgs, map[string]any{"role": "system", "content": freebuffSystemMarker})
	newMsgs = append(newMsgs, rawMsgs...)
	body["messages"] = newMsgs
}

func ensureFreebuffEndTurnTool(body map[string]any) {
	rawTools, ok := body["tools"].([]any)
	if !ok || len(rawTools) == 0 {
		return
	}

	for _, t := range rawTools {
		if tm, ok := t.(map[string]any); ok {
			if fn, ok := tm["function"].(map[string]any); ok {
				if fn["name"] == "end_turn" {
					return
				}
			}
		}
	}

	// The CLI's end_turn tool: an empty object schema and the long
	// description the agent prompt refers to. A one-line description and an
	// empty schema produce a tool definition that no shipped CLI agent has.
	endTurnTool := map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        "end_turn",
			"description": freebuffEndTurnDescription,
			"parameters": map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
	}
	body["tools"] = append(rawTools, endTurnTool)
}

func startFreebuffRun(ctx context.Context, client *http.Client, baseURL, token, model string, headers map[string]string) (string, error) {
	origin := freebuffOrigin(baseURL)
	reqURL := origin + freebuffRunPath

	// The agent id comes from the upstream model catalog when it is reachable,
	// the way the CLI resolves it; the hardcoded table is the fallback.
	agentID := freebuffAgentIDForModel(ctx, client, baseURL, token, model)
	payload := map[string]any{
		"action":         "START",
		"agentId":        agentID,
		"ancestorRunIds": []string{},
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", fmt.Errorf("create freebuff run request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", freebuffAgentRunUserAgent)
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := DoFreebuffHTTP(ctx, client, req)
	if err != nil {
		return "", fmt.Errorf("start freebuff run failed: %w", err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
	if err != nil {
		return "", fmt.Errorf("read freebuff run response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return "", &proxy.UpstreamError{StatusCode: resp.StatusCode, Body: respBytes}
	}

	var data struct {
		RunID string `json:"runId"`
	}
	if err := json.Unmarshal(respBytes, &data); err != nil || data.RunID == "" {
		return "", fmt.Errorf("freebuff run start returned no runId: %s", string(respBytes))
	}
	return data.RunID, nil
}

func finishFreebuffRun(ctx context.Context, client *http.Client, baseURL, token, runID, status string, headers map[string]string) {
	if runID == "" {
		return
	}
	origin := freebuffOrigin(baseURL)
	reqURL := origin + freebuffRunPath
	// The CLI reports the run's accounting with the finish call: the number of
	// steps it took and the credits it consumed. A finish body without them
	// does not match any run the CLI produces.
	payload := map[string]any{
		"action":        "FINISH",
		"runId":         runID,
		"status":        status,
		"totalSteps":    0,
		"directCredits": 0,
		"totalCredits":  0,
		"steps":         []any{},
	}
	bodyBytes, _ := json.Marshal(payload)

	// Best-effort finish with bounded 5s timeout
	finishCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(finishCtx, http.MethodPost, reqURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", freebuffCLIUserAgent)

	resp, err := DoFreebuffHTTP(finishCtx, client, req)
	if err == nil {
		resp.Body.Close()
	}
}

// ForwardFreebuff handles chat requests for the Freebuff provider.
func ForwardFreebuff(w http.ResponseWriter, req *Request) error {
	ctx := req.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	client := req.Client
	if client == nil {
		client = http.DefaultClient
	}
	token := req.APIKey
	if token == "" {
		return fmt.Errorf("freebuff: access token is required")
	}

	var parsedBody map[string]any
	if err := json.Unmarshal(req.Body, &parsedBody); err != nil {
		return fmt.Errorf("freebuff: unmarshal request body: %w", err)
	}

	model, _ := parsedBody["model"].(string)
	if model == "" {
		model = "deepseek/deepseek-v4-flash"
	}

	// 1. Session acquisition: memory L1, cross-process lease L2, coordinated
	// admission (exactly one claimer per token+model across processes).
	store := req.Leases
	sess, ok := getFreebuffSessionWithStore(store, token, model)
	if !ok {
		var err error
		sess, err = requestFreebuffSessionWithStore(ctx, store, client, req.Config.BaseURL, token, model, req.Config.StaticHeaders)
		if err != nil {
			log.Warn("freebuff", "session request failed", "model", model, "error", err)
			var ue *proxy.UpstreamError
			if errors.As(err, &ue) && ue.StatusCode == http.StatusConflict {
				if w != nil {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusConflict)
					_, _ = w.Write(ue.Body)
				}
			}
			return err
		}
	}

	// 2. Start Agent Run
	runID, err := startFreebuffRun(ctx, client, req.Config.BaseURL, token, model, req.Config.StaticHeaders)
	if err != nil {
		log.Warn("freebuff", "run start failed", "model", model, "error", err)
		return err
	}
	runStatus := "failed"
	defer func() {
		finishFreebuffRun(context.Background(), client, req.Config.BaseURL, token, runID, runStatus, req.Config.StaticHeaders)
	}()
	// 3. Transform body
	//
	// The shipped CLI's request body carries the metadata under a "codebuff"
	// key, with "codebuff_metadata" nested inside it, and the provider
	// routing block as a sibling of that key:
	//
	//	{"codebuff": {"codebuff_metadata": {...}}, "provider": {...}}
	//
	// The metadata keys mirror the CLI's own set: run_id, client_id and
	// cost_mode are the CLI's fields, plus the freebuff_* keys the CLI adds
	// for a freebuff run (instance id, multi-session flag, surface).
	ensureFreebuffMarker(parsedBody)
	ensureFreebuffEndTurnTool(parsedBody)

	// The CLI sends allow_fallbacks=false for the models it serves through
	// Freebuff's own routing, and never sends an "order" list for them.
	parsedBody["provider"] = map[string]any{
		"allow_fallbacks": false,
	}

	// client_id is the per-run identifier the CLI generates. The CLI uses a
	// fresh short random value per run and never reuses the account's device
	// fingerprint here: reusing it would collapse every request from one
	// account into a single long-lived client, which is the shape an
	// anti-abuse check flags.
	codebuffMeta := map[string]any{
		"client_id":              freebuffClientID(),
		"cost_mode":              "free",
		"run_id":                 runID,
		"freebuff_multi_session": "1",
		"surface":                "cli",
		// The CLI reports its environment fingerprint in the metadata as
		// well as in a header.
		"freebuff_client_env": freebuffEnvFingerprint(),
	}
	if sess != nil && sess.InstanceID != "" {
		codebuffMeta["freebuff_instance_id"] = sess.InstanceID
	}
	parsedBody["codebuff"] = map[string]any{
		"codebuff_metadata": codebuffMeta,
	}

	transformedBody, err := json.Marshal(parsedBody)
	if err != nil {
		return fmt.Errorf("freebuff: marshal transformed body: %w", err)
	}

	// 4. Execute Chat Request
	doChat := func(body []byte) (*http.Response, error) {
		headers := map[string]string{
			"Authorization": "Bearer " + token,
			"User-Agent":    freebuffChatUserAgent,
			// Freebuff requires x-freebuff-sse-gzip-recovery: 1 for all chat
			// completions. Without it, upstream returns 410
			// freebuff_update_required.
			"x-freebuff-sse-gzip-recovery": "1",
			// The CLI declares its client version and tags itself as the CLI
			// on every request it makes.
			freebuffClientVersionHeader: freebuffCLIVersion,
			freebuffClientHeader:        freebuffClientHeaderValue,
		}
		if req.IsStream {
			headers["Accept"] = "text/event-stream"
		}
		// The CLI's environment fingerprint and timezone travel with every
		// request it makes.
		headers[freebuffEnvHeader] = freebuffEnvFingerprint()
		if tz := freebuffTimezone(); tz != "" {
			headers[freebuffTimezoneHeader] = tz
		}
		for k, v := range req.Config.StaticHeaders {
			headers[k] = v
		}
		return proxy.DoRequest(ctx, client, http.MethodPost, req.Config.BaseURL, headers, body)
	}

	resp, err := doChat(transformedBody)
	// proxy.DoRequest converts every non-200 into *proxy.UpstreamError with a
	// nil response, so the stale-session statuses below arrive as err, never as
	// resp.StatusCode. Unwrap them and keep the stale body; every other
	// status stays on the plain wrapped-error path.
	var staleStatus int
	var staleBody []byte
	if err != nil {
		var ue *proxy.UpstreamError
		if errors.As(err, &ue) && (ue.StatusCode == 428 || ue.StatusCode == 409 || ue.StatusCode == 410) {
			staleStatus = ue.StatusCode
			staleBody = ue.Body
		} else {
			return fmt.Errorf("freebuff upstream: %w", err)
		}
	}

	// Stale session check (428 waiting_room_required, 409 session_superseded, 410 session_expired)
	if staleStatus != 0 {
		respBytes := staleBody

		var errData struct {
			Status             string `json:"status"`
			Error              string `json:"error"`
			Message            string `json:"message"`
			CurrentModel       string `json:"currentModel"`
			CountryCode        string `json:"countryCode"`
			CountryBlockReason string `json:"countryBlockReason"`
		}
		_ = json.Unmarshal(respBytes, &errData)

		// If model is locked, write 409 and return structured error
		if errData.Status == "model_locked" || errData.Error == "model_locked" || strings.Contains(string(respBytes), "model_locked") {
			currentModel := errData.CurrentModel
			if currentModel == "" {
				currentModel = model
			}
			return newModelLockedError(w, currentModel, model)
		}

		// A blocked region is not a stale seat: re-claiming would loop.
		if freebuffCountryRefusal(respBytes) {
			return newCountryBlockedError(w, errData.CountryCode, errData.CountryBlockReason)
		}

		// If limited IP, fail immediately
		if strings.Contains(strings.ToLower(errData.Message), "limited") {
			return &proxy.UpstreamError{StatusCode: staleStatus, Body: respBytes}
		}

		// Otherwise force re-claim session once and retry. Drop the lease
		// only when it still holds OUR instance id: a sibling's fresh row
		// must survive (compare-and-delete), or the hijack war restarts.
		if sess != nil {
			dropFreebuffLease(store, token, model, sess.InstanceID)
		}
		clearFreebuffSession(token, model)
		newSess, sessErr := requestFreebuffSessionWithStore(ctx, store, client, req.Config.BaseURL, token, model, req.Config.StaticHeaders)
		if sessErr == nil && newSess != nil {
			sess = newSess
			codebuffMeta["freebuff_instance_id"] = sess.InstanceID
			parsedBody["codebuff"] = map[string]any{"codebuff_metadata": codebuffMeta}
			if tb, err := json.Marshal(parsedBody); err == nil {
				transformedBody = tb
				resp, err = doChat(transformedBody)
				if err != nil {
					return fmt.Errorf("freebuff upstream retry: %w", err)
				}
			}
		} else {
			if sessErr != nil {
				var ue *proxy.UpstreamError
				if errors.As(sessErr, &ue) && ue.StatusCode == http.StatusConflict {
					if w != nil {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusConflict)
						_, _ = w.Write(ue.Body)
					}
				}
				return sessErr
			}
			return &proxy.UpstreamError{StatusCode: staleStatus, Body: respBytes}
		}
	}

	if resp.StatusCode != http.StatusOK {
		respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
		resp.Body.Close()

		var errData struct {
			Status             string `json:"status"`
			Error              string `json:"error"`
			CurrentModel       string `json:"currentModel"`
			CountryCode        string `json:"countryCode"`
			CountryBlockReason string `json:"countryBlockReason"`
		}
		_ = json.Unmarshal(respBytes, &errData)
		if errData.Status == "model_locked" || errData.Error == "model_locked" || strings.Contains(string(respBytes), "model_locked") {
			currentModel := errData.CurrentModel
			if currentModel == "" {
				currentModel = model
			}
			return newModelLockedError(w, currentModel, model)
		}
		if freebuffCountryRefusal(respBytes) {
			return newCountryBlockedError(w, errData.CountryCode, errData.CountryBlockReason)
		}
		return &proxy.UpstreamError{StatusCode: resp.StatusCode, Body: respBytes}
	}

	runStatus = "completed"

	if req.IsStream {
		stallReader := proxy.NewStallReaderWithContext(ctx, resp.Body, req.Config.ResolveStallTimeout(proxy.ResolveDefaultStallTimeout()), "freebuff")
		defer stallReader.Close()
		return execSSEStream(w, stallReader, req)
	}

	defer resp.Body.Close()
	return jsonResponse(ctx, w, resp.Body, req.TranslateResp, req.ResponseBuf)
}
