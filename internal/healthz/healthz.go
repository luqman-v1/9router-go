package healthz

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
)

type localNode struct {
	ID      string
	Type    string
	Prefix  string
	BaseURL string
}

// NodeStatus is one node's last probe result. Healthy stays true until a
// probe says otherwise — an unchecked node reads as an optimistic node,
// matching OmniRoute's isNodeHealthy default.
type NodeStatus struct {
	ID                  string `json:"id"`
	Prefix              string `json:"prefix,omitempty"`
	Healthy             bool   `json:"healthy"`
	ConsecutiveFailures int    `json:"consecutiveFailures"`
	ResponseTimeMs      int64  `json:"responseTimeMs,omitempty"`
	LastError           string `json:"lastError,omitempty"`
}

var (
	nodeMu    sync.RWMutex
	nodeStats = map[string]NodeStatus{}
)

// NodeSnapshot renders the store for the monitoring endpoint, ordered by id
// so consecutive polls diff cleanly.
func NodeSnapshot() []NodeStatus {
	nodeMu.RLock()
	defer nodeMu.RUnlock()
	out := make([]NodeStatus, 0, len(nodeStats))
	for _, s := range nodeStats {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func prevStatus(id string) NodeStatus {
	nodeMu.RLock()
	defer nodeMu.RUnlock()
	return nodeStats[id]
}

var probeBackoff = []time.Duration{30 * time.Second, 60 * time.Second, 120 * time.Second, 300 * time.Second}

func nextProbeDelay(maxFailures int) time.Duration {
	i := maxFailures
	if i >= len(probeBackoff) {
		i = len(probeBackoff) - 1
	}
	if i < 0 {
		i = 0
	}
	return probeBackoff[i]
}

const (
	// initialProbeDelay waits for the server to finish booting before the
	// first sweep.
	initialProbeDelay = 15 * time.Second
	// nodeProbeTimeout is the per-node HTTP budget; a node that cannot
	// answer a model list in 5s is not a node routing can wait on.
	nodeProbeTimeout = 5 * time.Second
	// EnvDisableNodeSweep kills the sweep, for tests and for operators who
	// never configure a local node.
	EnvDisableNodeSweep = "9ROUTER_DISABLE_LOCAL_HEALTHCHECK"
)

func disableNodeSweep() bool {
	switch strings.ToLower(strings.TrimSpace(getenv(EnvDisableNodeSweep))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func isLocalNodeURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return false
	}
	host := u.Hostname()
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback() || ip.IsPrivate()
	}
	return false
}

func routableLocalNodes(nodes []localNode, activeProviders, modelProviders map[string]bool) []localNode {
	var local []localNode
	for _, n := range nodes {
		if n.ID == "" || n.BaseURL == "" || !isLocalNodeURL(n.BaseURL) {
			continue
		}
		local = append(local, n)
	}

	typeCount := map[string]int{}
	prefixCount := map[string]int{}
	for _, n := range local {
		if n.Type != "" {
			typeCount[n.Type]++
		}
		if n.Prefix != "" {
			prefixCount[n.Prefix]++
		}
	}

	out := make([]localNode, 0, len(local))
	for _, n := range local {
		switch {
		case activeProviders[n.ID], modelProviders[n.ID]:
			out = append(out, n)
		case n.Prefix != "" && prefixCount[n.Prefix] == 1 && modelProviders[n.Prefix]:
			out = append(out, n)
		case n.Type != "" && typeCount[n.Type] == 1 &&
			(activeProviders[n.Type] || modelProviders[n.Type]):
			out = append(out, n)
		}
	}
	return out
}

var nodeProbeClient = &http.Client{Timeout: nodeProbeTimeout}

func checkNode(ctx context.Context, node localNode, prev NodeStatus) NodeStatus {
	target := strings.TrimRight(node.BaseURL, "/") + "/models"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return failedNode(node, prev, err.Error())
	}

	start := time.Now()
	resp, err := nodeProbeClient.Do(req)
	elapsed := time.Since(start).Milliseconds()
	if err != nil {
		return failedNode(node, prev, err.Error())
	}
	defer func() { _ = resp.Body.Close() }()
	// Drain rather than abandon the body: a reused connection goes back to
	// the pool clean, so the next sweep does not re-dial.
	_, _ = io.Copy(io.Discard, resp.Body)

	status := NodeStatus{
		ID:             node.ID,
		Prefix:         node.Prefix,
		ResponseTimeMs: elapsed,
	}
	if resp.StatusCode >= 400 && resp.StatusCode != http.StatusUnauthorized {
		status.LastError = fmt.Sprintf("HTTP %d", resp.StatusCode)
		status.ConsecutiveFailures = prev.ConsecutiveFailures + 1
		return status
	}
	status.Healthy = true
	return status
}

func failedNode(node localNode, prev NodeStatus, lastError string) NodeStatus {
	return NodeStatus{
		ID:                  node.ID,
		Prefix:              node.Prefix,
		ConsecutiveFailures: prev.ConsecutiveFailures + 1,
		LastError:           lastError,
	}
}

type sweepSources struct {
	nodes           func() ([]localNode, error)
	activeProviders func() (map[string]bool, error)
	modelProviders  func() (map[string]bool, error)
}

func sweep(ctx context.Context, src sweepSources) {
	nodes, err := src.nodes()
	if err != nil {
		log.Error("healthz", "failed to load provider nodes", "error", err)
		return
	}
	active, err := src.activeProviders()
	if err != nil {
		log.Error("healthz", "failed to load connections", "error", err)
		return
	}
	modelBacked, err := src.modelProviders()
	if err != nil {
		log.Error("healthz", "failed to load model rows", "error", err)
		return
	}

	local := routableLocalNodes(nodes, active, modelBacked)
	pruneNodes(local)
	if len(local) == 0 {
		return
	}

	var wg sync.WaitGroup
	for _, node := range local {
		wg.Add(1)
		go func(node localNode) {
			defer wg.Done()
			prev := prevStatus(node.ID)
			next := checkNode(ctx, node, prev)
			if prev.ID != "" && prev.Healthy != next.Healthy {
				state := "unhealthy"
				if next.Healthy {
					state = "healthy"
				}
				log.Info("healthz", fmt.Sprintf("%s is now %s", node.PrefixOrID(), state))
			}
			nodeMu.Lock()
			nodeStats[node.ID] = next
			nodeMu.Unlock()
		}(node)
	}
	wg.Wait()
}

func (n localNode) PrefixOrID() string {
	if n.Prefix != "" {
		return n.Prefix
	}
	return n.ID
}

func pruneNodes(local []localNode) {
	current := make(map[string]bool, len(local))
	for _, n := range local {
		current[n.ID] = true
	}
	nodeMu.Lock()
	defer nodeMu.Unlock()
	for id := range nodeStats {
		if !current[id] {
			delete(nodeStats, id)
		}
	}
}

// StartNodeSweep runs the background sweep, bound to the process lifetime:
// the first pass lands after initialProbeDelay and each pass schedules the
// next from the worst node in the cache. It is a no-op when the kill switch
// is set or there is no repository.
func StartNodeSweep(ctx context.Context, repo *db.Repo) {
	if repo == nil || disableNodeSweep() {
		return
	}
	src := nodeSources(repo)
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(initialProbeDelay):
		}
		for {
			if ctx.Err() != nil {
				return
			}
			sweep(ctx, src)
			nodeMu.RLock()
			worst := 0
			for _, s := range nodeStats {
				if s.ConsecutiveFailures > worst {
					worst = s.ConsecutiveFailures
				}
			}
			nodeMu.RUnlock()
			select {
			case <-ctx.Done():
				return
			case <-time.After(nextProbeDelay(worst)):
			}
		}
	}()
}

func nodeSources(repo *db.Repo) sweepSources {
	return sweepSources{
		nodes: func() ([]localNode, error) {
			rows, err := repo.GetProviderNodes()
			if err != nil {
				return nil, err
			}
			out := make([]localNode, 0, len(rows))
			for _, n := range rows {
				if n == nil {
					continue
				}
				var data struct {
					Prefix  string `json:"prefix"`
					BaseURL string `json:"baseUrl"`
				}
				if err := json.Unmarshal([]byte(n.Data), &data); err != nil || data.BaseURL == "" {
					continue
				}
				node := localNode{ID: n.ID, Prefix: data.Prefix, BaseURL: data.BaseURL}
				if n.Type != nil {
					node.Type = *n.Type
				}
				out = append(out, node)
			}
			return out, nil
		},
		activeProviders: func() (map[string]bool, error) {
			conns, err := repo.GetProviderConnections("", true)
			if err != nil {
				return nil, err
			}
			out := map[string]bool{}
			for _, c := range conns {
				if c != nil && c.Provider != "" {
					out[c.Provider] = true
				}
			}
			return out, nil
		},
		modelProviders: func() (map[string]bool, error) {
			customs, err := repo.GetCustomModels()
			if err != nil {
				return nil, err
			}
			out := map[string]bool{}
			for _, cm := range customs {
				if cm != nil && cm.ProviderAlias != "" {
					out[cm.ProviderAlias] = true
				}
			}
			for id := range providers.KnownProviders {
				out[id] = true
			}
			return out, nil
		},
	}
}

var getenv = os.Getenv

// HandleNodeHealth serves GET /api/health/nodes: the monitoring surface the
// sweep's cache exists for (OmniRoute's getAllHealthStatuses). The SPA's
// consumption is a separate UI task; the endpoint is the API seam.
func HandleNodeHealth(w http.ResponseWriter, r *http.Request) {
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"localNodes": NodeSnapshot()})
}
