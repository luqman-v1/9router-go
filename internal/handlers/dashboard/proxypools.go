package dashboard

import (
	"context"
	"database/sql"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
)

func (h *DashboardHandler) countProxyPoolBindings() map[string]int {
	boundCounts := make(map[string]int)
	conns, _ := h.Repo.GetProviderConnections("", false)
	for _, c := range conns {
		if c == nil {
			continue
		}
		var dataMap map[string]any
		if c.Data != "" {
			_ = json.Unmarshal([]byte(c.Data), &dataMap)
		}
		poolID := handlerutil.GetString(dataMap, "proxyPoolId")
		if poolID == "" {
			if psd, ok := dataMap["providerSpecificData"].(map[string]any); ok {
				poolID = handlerutil.GetString(psd, "proxyPoolId")
			}
		}
		if poolID != "" {
			boundCounts[poolID]++
		}
	}
	if h.Repo == nil {
		return boundCounts
	}
	settings, err := h.Repo.GetSettings()
	if err != nil || settings == nil {
		return boundCounts
	}
	rotating := false
	for provider, strat := range settings.ProviderStrategies {
		// Same gate the chat path applies: only a NoAuth provider's
		// `rotateStrategy` means pool rotation, so counting rotation usage for
		// a keyed provider would refuse deletion of pools nobody rotates over.
		if db.IsProxyPoolRotation(strat.ProxyRotateStrategy) && providers.IsNoAuthProvider(provider) {
			rotating = true
		}
		if strat.ProxyPoolID != "" && strat.ProxyPoolID != "__none__" {
			boundCounts[strat.ProxyPoolID]++
		}
	}
	if rotating {
		// Rotation draws from every active pool, so each one counts as in use —
		// but only when nothing else already counts it. A pinned pool must not
		// read as two bindings, and a provider rotating over the pool it also
		// pins is still one binding.
		for _, id := range h.Repo.ActivePoolIDs() {
			if boundCounts[id] == 0 {
				boundCounts[id] = 1
			}
		}
	}
	return boundCounts
}

func isPoolRotationStrategy(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "round-robin", "roundrobin", "random":
		return true
	}
	return false
}

func (h *DashboardHandler) HandleGetProxyPools(w http.ResponseWriter, r *http.Request) {
	includeUsage := r.URL.Query().Get("includeUsage") == "true"
	pools, err := h.Repo.ListProxyPools()
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	if includeUsage {
		boundCounts := h.countProxyPoolBindings()

		for _, p := range pools {
			if id, ok := p["id"].(string); ok {
				p["boundConnectionCount"] = boundCounts[id]
			}
		}
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"proxyPools": pools,
	})
}

func (h *DashboardHandler) HandleCreateProxyPool(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer func() { _ = r.Body.Close() }()

	var req createProxyPoolRequest
	if verr := decodeProxyPoolJSON(body, &req); verr != nil {
		writeProxyPoolValidationError(w, verr.Field, verr.Reason)
		return
	}

	poolData, verr := validateCreateProxyPool(req)
	if verr != nil {
		writeProxyPoolValidationError(w, verr.Field, verr.Reason)
		return
	}

	created, err := h.Repo.InsertProxyPool(poolData)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	handlerutil.WriteJSON(w, http.StatusOK, created)
}

func (h *DashboardHandler) HandleUpdateProxyPool(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing proxy pool id")
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer func() { _ = r.Body.Close() }()

	var req updateProxyPoolRequest
	if verr := decodeProxyPoolJSON(body, &req); verr != nil {
		writeProxyPoolValidationError(w, verr.Field, verr.Reason)
		return
	}

	existing, err := h.Repo.GetProxyPool(id)
	if errors.Is(err, sql.ErrNoRows) {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "proxy pool not found")
		return
	}
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	updates, verr := buildUpdateProxyPoolMap(req, existing)
	if verr != nil {
		writeProxyPoolValidationError(w, verr.Field, verr.Reason)
		return
	}

	if err := h.Repo.UpdateProxyPool(id, updates); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			handlerutil.WriteJSONError(w, http.StatusNotFound, "proxy pool not found")
			return
		}
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"success": true})
}

// HandleDeleteProxyPool handles DELETE /api/proxy-pools/{id}.
// Upstream parity: refuse with 409 while connections are still bound to the pool.
func (h *DashboardHandler) HandleDeleteProxyPool(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing proxy pool id")
		return
	}

	if bound := h.countProxyPoolBindings()[id]; bound > 0 {
		handlerutil.WriteJSON(w, http.StatusConflict, map[string]any{
			"error":                "Proxy pool is currently in use",
			"boundConnectionCount": bound,
		})
		return
	}

	if err := h.Repo.DeleteProxyPool(id); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"success": true})
}

func (h *DashboardHandler) HandleTestProxyPool(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing proxy pool id")
		return
	}

	if _, err := h.Repo.GetProxyPool(id); err != nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "proxy pool not found")
		return
	}

	ok, latencyMs, errStr := h.probeProxyPoolOutcome(r.Context(), id)
	h.persistProxyPoolHealth(id, ok, latencyMs, errStr)

	body := map[string]any{"success": ok, "status": statusOf(ok), "latency": latencyMs}
	if !ok {
		body["error"] = errStr
	}
	handlerutil.WriteJSON(w, http.StatusOK, body)
}

func probeViaProxy(ctx context.Context, client *http.Client, probeURL string) (ok bool, latencyMs int64, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
	if err != nil {
		return false, 0, err
	}

	start := time.Now()
	resp, err := client.Do(req)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return false, 0, err
	}
	if resp.StatusCode >= 400 {
		return false, 0, fmt.Errorf("probe returned HTTP %d", resp.StatusCode)
	}
	return true, time.Since(start).Milliseconds(), nil
}

func probeFailureMessage(primary, secondary error) string {
	if secondary != nil {
		return secondary.Error()
	}
	if primary != nil {
		return primary.Error()
	}
	return ""
}

func (h *DashboardHandler) primaryProbeURL() string {
	if h.PrimaryProbeURL == "" {
		return DefaultPrimaryProbeURL
	}
	return h.PrimaryProbeURL
}

func (h *DashboardHandler) secondaryProbeURL() string {
	if h.SecondaryProbeURL == "" {
		return DefaultSecondaryProbeURL
	}
	return h.SecondaryProbeURL
}

func poolProbeTransport(targetURL string) (*http.Transport, string) {
	parsed, err := url.Parse(targetURL)
	if err != nil {
		return nil, "invalid proxy URL format"
	}
	if !proxy.ProxyURLDialable(targetURL) {
		return nil, "unsupported proxy protocol in " + parsed.Scheme
	}

	tr := proxy.NewSafeTransportForProxy(targetURL)
	// The probe opens one connection and discards it; keep-alives would leave
	// the socket to the idle timeout instead of closing with the request.
	tr.DisableKeepAlives = true
	return tr, ""
}
