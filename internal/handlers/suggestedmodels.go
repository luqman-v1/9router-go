package handlers

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/pricing"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
)

// suggestedModel mirrors the shape returned by the Next.js
// /api/providers/suggested-models endpoint.
type suggestedModel struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	ContextLength *int64 `json:"contextLength,omitempty"`
}

// Port of the FILTERS map in
// src/app/api/providers/suggested-models/filters.js (upstream 9router).
var (
	knownFreeOpencodeModels = pricing.KnownFreeModels
	deadFreeOpencodeModels  = map[string]bool{"deepseek-v4-flash-free": true}
)

func getString(m map[string]any, key string) string {
	if s, ok := m[key].(string); ok {
		return s
	}
	return ""
}

func getFloat(m map[string]any, key string) (float64, bool) {
	switch v := m[key].(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	}
	return 0, false
}

func getBool(m map[string]any, key string) bool {
	if b, ok := m[key].(bool); ok {
		return b
	}
	return false
}

func filterOpenRouterFree(models []map[string]any) []suggestedModel {
	out := []suggestedModel{}
	for _, m := range models {
		pricing, _ := m["pricing"].(map[string]any)
		clen, ok := getFloat(m, "context_length")
		if !ok || clen < 200000 {
			continue
		}
		if pricing == nil || getString(pricing, "prompt") != "0" || getString(pricing, "completion") != "0" {
			continue
		}
		n := int64(clen)
		out = append(out, suggestedModel{ID: getString(m, "id"), Name: getString(m, "name"), ContextLength: &n})
	}
	sort.Slice(out, func(i, j int) bool {
		var a, b int64
		if out[i].ContextLength != nil {
			a = *out[i].ContextLength
		}
		if out[j].ContextLength != nil {
			b = *out[j].ContextLength
		}
		return a > b
	})
	return out
}

func filterOpencodeFree(models []map[string]any) []suggestedModel {
	out := []suggestedModel{}
	for _, m := range models {
		id := getString(m, "id")
		if id == "" || deadFreeOpencodeModels[id] {
			continue
		}
		free := strings.HasSuffix(id, "-free")
		if !free {
			for _, k := range knownFreeOpencodeModels {
				if id == k {
					free = true
					break
				}
			}
		}
		if !free {
			continue
		}
		out = append(out, suggestedModel{ID: id, Name: id})
	}
	return out
}

func filterMimoFree(models []map[string]any) []suggestedModel {
	out := []suggestedModel{}
	for _, m := range models {
		id := getString(m, "id")
		name := getString(m, "name")
		if id == "" {
			continue
		}
		if !strings.HasPrefix(id, "mimo") && !strings.Contains(strings.ToLower(name), "mimo") {
			continue
		}
		if name == "" {
			name = id
		}
		out = append(out, suggestedModel{ID: id, Name: name})
	}
	return out
}

func filterAirforceFree(models []map[string]any) []suggestedModel {
	out := []suggestedModel{}
	for _, m := range models {
		id := getString(m, "id")
		if id == "" {
			continue
		}
		free := getString(m, "tier") == "free" || strings.HasSuffix(id, ":free")
		if !free || !getBool(m, "supports_chat") {
			continue
		}
		if mt := getString(m, "media_type"); mt != "" && mt != "chat" && mt != "text" {
			continue
		}
		name := getString(m, "name")
		if name == "" {
			name = id
		}
		sm := suggestedModel{ID: id, Name: name}
		if clen, ok := getFloat(m, "context_length"); ok {
			n := int64(clen)
			sm.ContextLength = &n
		}
		out = append(out, sm)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// filterMinimaxCode reads MiniMax Code's live catalogue. Its shape is an
// object, not a model list:
//
//	{providers:[{providerId:"minimax", config:{models:{<id>:{name, limit, …}}}}]}
//
// so the payload is unwrapped here rather than in the fetch, where every other
// provider's filter receives a flat array.
func filterMinimaxCode(envelopes []map[string]any) []suggestedModel {
	for _, env := range envelopes {
		providers, _ := env["providers"].([]any)
		for _, raw := range providers {
			p, ok := raw.(map[string]any)
			if !ok || getString(p, "providerId") != "minimax" {
				continue
			}
			config, _ := p["config"].(map[string]any)
			models, _ := config["models"].(map[string]any)
			out := make([]suggestedModel, 0, len(models))
			for id, rawModel := range models {
				m, ok := rawModel.(map[string]any)
				if !ok || id == "" {
					continue
				}
				sm := suggestedModel{ID: id, Name: getString(m, "name")}
				if sm.Name == "" {
					sm.Name = id
				}
				if limit, ok := m["limit"].(map[string]any); ok {
					if clen, ok := getFloat(limit, "context"); ok && clen > 0 {
						n := int64(clen)
						sm.ContextLength = &n
					}
				}
				out = append(out, sm)
			}
			sort.Slice(out, func(i, j int) bool { return contextLengthOf(out[i]) > contextLengthOf(out[j]) })
			return out
		}
	}
	return []suggestedModel{}
}

func filterNousFree(models []map[string]any) []suggestedModel {
	nousModels := providers.NormalizeNousFreeModels(models)
	out := make([]suggestedModel, 0, len(nousModels))
	for _, m := range nousModels {
		out = append(out, suggestedModel{
			ID:            m.ID,
			Name:          m.Name,
			ContextLength: m.ContextLength,
		})
	}
	return out
}

// filterCommandCodeFree keeps Command Code's free tiers. Its catalogue carries
// no pricing block, so a zero-credit model is signalled only by a trailing
// ":free" or "-free" on the id — reflection/beam:free, stealth/glyph-cluster:free
// and poolside/laguna-s-2.1-free are the ones live today. The same convention
// filterOpencodeFree reads, without its dead-id table: Command Code has never
// published an id that answers "unavailable".
func filterCommandCodeFree(models []map[string]any) []suggestedModel {
	out := []suggestedModel{}
	for _, m := range models {
		id := getString(m, "id")
		if id == "" {
			continue
		}
		if !strings.HasSuffix(id, ":free") && !strings.HasSuffix(id, "-free") {
			continue
		}
		name := getString(m, "name")
		if name == "" {
			name = id
		}
		sm := suggestedModel{ID: id, Name: name}
		if clen, ok := getFloat(m, "context_length"); ok {
			n := int64(clen)
			sm.ContextLength = &n
		}
		out = append(out, sm)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// filterCommandCodeAll keeps every id the Provider API serves, free and paid.
//
// The commandcode-goat provider routes per model — Claude ids to /messages,
// open and OpenAI ids to /chat/completions or /responses — so the whole
// catalogue is importable, not only the zero-credit tiers the older
// `commandcode-free` filter keeps. Importing a subset would leave the operator
// unable to reach the lanes this provider exists to expose.
func filterCommandCodeAll(models []map[string]any) []suggestedModel {
	out := make([]suggestedModel, 0, len(models))
	for _, m := range models {
		id := getString(m, "id")
		if id == "" {
			continue
		}
		name := getString(m, "name")
		if name == "" {
			name = id
		}
		sm := suggestedModel{ID: id, Name: name}
		if clen, ok := getFloat(m, "context_length"); ok {
			n := int64(clen)
			sm.ContextLength = &n
		}
		out = append(out, sm)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// filterVercelFree keeps Vercel AI Gateway's zero-priced chat models. Its
// catalogue spells the price keys input/output rather than openrouter's
// prompt/completion, and the window context_window rather than context_length,
// so filterOpenRouterFree cannot be reused as-is.
//
// The 200k floor is what separates the free tier from the free *evaluation*
// tier: Vercel also zero-prices four baseten/convai evaluation models at
// 8k–16k context, and a row that small is not a chat seat an operator would
// add to a combo. Probing live leaves five language models above the floor —
// nvidia/nemotron-3.5-lightning-free, poolside/laguna-s-2.1-free,
// reflection/beam, reflection/beam-free and stealth/glyph-cluster.
func filterVercelFree(models []map[string]any) []suggestedModel {
	out := []suggestedModel{}
	for _, m := range models {
		id := getString(m, "id")
		if id == "" {
			continue
		}
		pricing, _ := m["pricing"].(map[string]any)
		if pricing == nil || getString(pricing, "input") != "0" || getString(pricing, "output") != "0" {
			continue
		}
		clen, ok := getFloat(m, "context_window")
		if !ok || clen < 200000 {
			continue
		}
		name := getString(m, "name")
		if name == "" {
			name = id
		}
		n := int64(clen)
		out = append(out, suggestedModel{ID: id, Name: name, ContextLength: &n})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// contextLengthOf reads an optional context window for sorting.
func contextLengthOf(m suggestedModel) int64 {
	if m.ContextLength == nil {
		return 0
	}
	return *m.ContextLength
}

// suggestedModelsURLAllowed judges a caller-supplied catalogue URL: http/https
// only, and an IP-literal host must not be loopback, private, link-local or
// otherwise reserved. Hostnames are not resolved here — the strict dialer
// re-judges every resolved address at dial time, which is the rebinding-safe
// check. ctx may carry the dial guard's WithAllowLoopback opt-in for the
// initial URL (an operator-pointed local feed); redirect hops are judged with
// context.Background instead, because a redirect target is chosen by the feed,
// never by the operator.
func suggestedModelsURLAllowed(ctx context.Context, u *url.URL) bool {
	if u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return false
	}
	host := u.Hostname()
	if i := strings.IndexByte(host, '%'); i >= 0 {
		// netguard.ParseIP's zone rule: net.ParseIP answers nil for "::1%lo".
		host = host[:i]
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return true
	}
	if ip.IsLoopback() && proxy.IsLoopbackAllowed(ctx) {
		return true
	}
	return !proxy.IsPrivateIP(ip)
}

// HandleSuggestedModels serves GET /api/providers/suggested-models?url=..&type=..,
// proxying a provider's public model catalog through one of the upstream
// FILTERS and returning { data: [...] } (empty array on any failure).
func HandleSuggestedModels(w http.ResponseWriter, r *http.Request) {
	feedURL := r.URL.Query().Get("url")
	filterType := r.URL.Query().Get("type")
	if feedURL == "" || filterType == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "Missing url or type")
		return
	}

	var filter func([]map[string]any) []suggestedModel
	switch filterType {
	case "openrouter-free":
		filter = filterOpenRouterFree
	case "opencode-free":
		filter = filterOpencodeFree
	case "mimo-free":
		filter = filterMimoFree
	case "airforce-free":
		filter = filterAirforceFree
	case "minimax-code":
		filter = filterMinimaxCode
	case "nous-free":
		filter = filterNousFree
	case "commandcode-free":
		filter = filterCommandCodeFree
	case "commandcode-all":
		filter = filterCommandCodeAll
	case "vercel-free":
		filter = filterVercelFree
	case "free-pi":
		filter = filterFreePi
	default:
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "Unknown filter type")
		return
	}

	parsedFeed, err := url.Parse(feedURL)
	if err != nil || !suggestedModelsURLAllowed(r.Context(), parsedFeed) {
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"data": []suggestedModel{}})
		return
	}

	client := &http.Client{
		Timeout: 15 * time.Second,
		// The URL is caller-supplied (?url=) and every API-key holder reaches
		// this endpoint, so it gets the vision bridge's guard: the strict dial
		// refuses loopback/RFC1918/link-local/metadata on every resolved
		// address regardless of ALLOW_PRIVATE_NETWORKING. Not
		// FallbackTransport: its direct leg would re-dial leniently after a
		// proxy failure and reach the target the guard refused.
		Transport: proxy.NewStrictSafeTransport(),
		// Each redirect hop is re-judged before it is followed, without the
		// loopback opt-in: the feed's own redirects point wherever it wants.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if !suggestedModelsURLAllowed(context.Background(), req.URL) {
				return fmt.Errorf("suggested-models: refusing redirect to non-public target")
			}
			return nil
		},
	}
	// The feed is a provider's public catalogue, and the providers that need
	// this most are the Cloudflare-fronted ones: Nous Research's edge answers
	// the Go default identity with HTTP 403 "Attention Required!", which the
	// >=400 branch below would report as an empty catalogue.
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, feedURL, nil)
	if err != nil {
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"data": []suggestedModel{}})
		return
	}
	req.Header.Set(constants.HeaderUserAgent, constants.DefaultClientUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"data": []suggestedModel{}})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"data": []suggestedModel{}})
		return
	}

	var payload any
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil || json.Unmarshal(body, &payload) != nil {
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"data": []suggestedModel{}})
		return
	}
	var raw []any
	if obj, ok := payload.(map[string]any); ok {
		if d, ok := obj["data"].([]any); ok {
			raw = d
		} else if d, ok := obj["models"].([]any); ok {
			raw = d
		} else if _, isEnvelope := obj["providers"]; isEnvelope {
			// MiniMax Code's catalogue is an object, not a model list. It rides
			// in as a single-element array so every filter keeps the same
			// array-in contract and only this one unwraps it.
			raw = []any{obj}
		}
	} else if arr, ok := payload.([]any); ok {
		raw = arr
	}
	models := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			models = append(models, m)
		}
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"data": filter(models)})
}

func filterFreePi(models []map[string]any) []suggestedModel {
	out := make([]suggestedModel, 0, len(models))
	for _, m := range models {
		id := getString(m, "id")
		if id == "" {
			continue
		}
		name := getString(m, "name")
		if name == "" {
			name = id
		}
		out = append(out, suggestedModel{ID: id, Name: name})
	}
	return out
}
