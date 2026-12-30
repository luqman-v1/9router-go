package dashboard

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/samber/lo"

	"9router/proxy/internal/combos/smart"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/modelintel"
	"9router/proxy/internal/providers"
)

func (h *DashboardHandler) HandleComboSmartPreview(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing combo id")
		return
	}
	combo, err := h.Repo.GetComboById(id)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if combo == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "combo not found")
		return
	}

	body, err := readJSONBody(r)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}

	var rules []smart.Rule
	if _, ok := body["matchRules"]; ok {
		rules, err = smart.DecodeRules(body["matchRules"])
	} else {
		rules, err = smart.ParseRules(combo.MatchRules)
	}
	if err != nil {
		writeSmartRuleError(w, "INVALID_RULE", err.Error())
		return
	}
	if code, msg := smart.ValidateAll(rules); code != "" {
		writeSmartRuleError(w, code, msg)
		return
	}

	members, err := comboModels(combo.Models)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	candidates, err := h.smartComboCandidates(r.Context())
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	res, err := smart.Preview(members, rules, candidates)
	if err != nil {
		writeSmartRuleError(w, "INVALID_RULE", err.Error())
		return
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"combo":      combo.Name,
		"candidates": len(candidates),
		"models":     res.Models,
		"added":      res.Added,
		"removed":    res.Removed,
		"rules":      res.Rules,
	})
}

func (h *DashboardHandler) HandleComboSmartLoad(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing combo id")
		return
	}
	combo, err := h.Repo.GetComboById(id)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if combo == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "combo not found")
		return
	}
	body, err := readJSONBody(r)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	var rules []smart.Rule
	if _, ok := body["matchRules"]; ok {
		rules, err = smart.DecodeRules(body["matchRules"])
	} else {
		rules, err = smart.ParseRules(combo.MatchRules)
	}
	if err != nil {
		writeSmartRuleError(w, "INVALID_RULE", err.Error())
		return
	}
	if code, msg := smart.ValidateAll(rules); code != "" {
		writeSmartRuleError(w, code, msg)
		return
	}
	members, err := comboModels(combo.Models)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	candidates, err := h.smartComboCandidates(r.Context())
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	res, err := smart.Preview(members, rules, candidates)
	if err != nil {
		writeSmartRuleError(w, "INVALID_RULE", err.Error())
		return
	}
	// Nothing to do is not an error: the operator pressed the button and the
	// rules already describe the membership.
	if len(res.Added) == 0 && len(res.Removed) == 0 {
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"combo": combo.Name, "added": []string{}, "removed": []string{},
			"models": res.Models, "changed": false,
		})
		return
	}
	// The write goes through ReconcileCombo so the membership and the rule
	// snapshots land in one transaction, the same way the automatic half does
	// it: a read-modify-write racing an operator edit would otherwise drop the
	// edit. The rules travel with the models because the snapshot each rule
	// carries is what a later reconcile reads to know which members it owns.
	changed, err := h.Repo.ReconcileCombo(r.Context(), id,
		func(models []string, _ []smart.Rule) ([]string, []smart.Rule, bool) {
			return res.Models, rules, true
		})
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !changed {
		// The row vanished between the read above and the write: nothing was
		// written, and saying so beats reporting a delta that never landed.
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"combo": combo.Name, "added": []string{}, "removed": []string{},
			"models": res.Models, "changed": false,
		})
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"combo":   combo.Name,
		"added":   res.Added,
		"removed": res.Removed,
		"models":  res.Models,
		"changed": true,
	})
}

func decodeComboRules(v any) (encoded string, hasRules bool, code, msg string) {
	if v == nil {
		return "", false, "", ""
	}
	rules, err := smart.DecodeRules(v)
	if err != nil {
		return "", true, "INVALID_RULE", err.Error()
	}
	if code, msg := smart.ValidateAll(rules); code != "" {
		return "", true, code, msg
	}
	encoded, err = smart.EncodeRules(rules)
	if err != nil {
		return "", true, "INVALID_RULE", err.Error()
	}
	return encoded, true, "", ""
}

func (h *DashboardHandler) HandleReconcileSmartCombos(w http.ResponseWriter, r *http.Request) {
	only := strings.TrimSpace(r.URL.Query().Get("id"))
	res, err := h.reconcileSmartCombos(r.Context(), only)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"status":     "ok",
		"reconciled": res.Reconciled,
		"added":      res.Added,
		"removed":    res.Removed,
	})
}

type smartReconcileResult struct {
	Reconciled int      `json:"reconciled"`
	Added      []string `json:"added"`
	Removed    []string `json:"removed"`
}

func (h *DashboardHandler) reconcileSmartCombos(ctx context.Context, onlyID string) (smartReconcileResult, error) {
	ids, err := h.Repo.ComboIDsWithRules(ctx)
	if err != nil {
		return smartReconcileResult{}, err
	}
	if len(ids) == 0 {
		return smartReconcileResult{}, nil
	}
	if onlyID != "" && !slices.Contains(ids, onlyID) {
		// Nothing to do rather than an error: the combo may simply have no
		// rules, and the caller asked for a reconcile, not a validation.
		return smartReconcileResult{}, nil
	}

	candidates, err := h.smartComboCandidates(ctx)
	if err != nil {
		return smartReconcileResult{}, err
	}

	res := smartReconcileResult{}
	for _, id := range ids {
		if onlyID != "" && id != onlyID {
			continue
		}
		var ruleErr error
		changed, err := h.Repo.ReconcileCombo(ctx, id, func(members []string, rules []smart.Rule) ([]string, []smart.Rule, bool) {
			newMembers, newRules, dirty, err := smart.Reconcile(members, rules, candidates)
			if err != nil {
				ruleErr = err
				return members, rules, false
			}
			if dirty {
				added, removed := stringDiff(members, newMembers)
				res.Added = append(res.Added, added...)
				res.Removed = append(res.Removed, removed...)
			}
			return newMembers, newRules, dirty
		})
		if ruleErr != nil {
			return res, fmt.Errorf("combo %s: %w", id, ruleErr)
		}
		if err != nil {
			return res, err
		}
		if changed {
			res.Reconciled++
		}
	}
	return res, nil
}

func (h *DashboardHandler) reconcileSmartCombosBestEffort(ctx context.Context, reason string) {
	res, err := h.reconcileSmartCombos(ctx, "")
	if err != nil {
		log.Warn("smart-combo", "reconcile failed", "reason", reason, "error", err)
		return
	}
	if res.Reconciled == 0 {
		return
	}
	log.Info("smart-combo", "membership updated",
		"reason", reason, "combos", res.Reconciled,
		"added", len(res.Added), "removed", len(res.Removed))
}

func (h *DashboardHandler) smartComboCandidates(ctx context.Context) ([]smart.Candidate, error) {
	conns, err := h.Repo.GetProviderConnections("", true)
	if err != nil {
		return nil, fmt.Errorf("smart candidates: connections: %w", err)
	}
	active := make(map[string]bool, len(conns))
	for _, c := range conns {
		active[c.Provider] = true
	}
	disabled, err := h.disabledModelsByAlias()
	if err != nil {
		return nil, fmt.Errorf("smart candidates: disabled models: %w", err)
	}
	nodePrefixes, err := h.Repo.GetProviderNodePrefixMap()
	if err != nil {
		return nil, fmt.Errorf("smart candidates: provider nodes: %w", err)
	}
	// prefix -> node id, node id -> prefix, plus the set of aliases that
	// resolve to anything. The reverse map exists because the dashboard keys a
	// node's custom-model rows with the node id (ProviderDetailView stores
	// custom models under storageAlias = the node id) while every reader —
	// /v1/models, the resolver, a combo member — addresses them by the display
	// prefix the operator sees.
	prefixToNode := make(map[string]string, len(nodePrefixes))
	nodeIDToPrefix := make(map[string]string, len(nodePrefixes))
	knownAlias := make(map[string]bool, len(nodePrefixes)+len(providers.KnownProviders))
	for nodeID, prefix := range nodePrefixes {
		if prefix == "" {
			continue
		}
		prefixToNode[prefix] = nodeID
		nodeIDToPrefix[nodeID] = prefix
		knownAlias[prefix] = true
	}
	for providerID := range providers.KnownProviders {
		knownAlias[providerID] = true
		if alias := providers.GetProviderAlias(providerID); alias != "" {
			knownAlias[alias] = true
		}
	}

	out := make([]smart.Candidate, 0, 256)
	for providerID := range active {
		alias := providers.GetProviderAlias(providerID)
		if alias == "" {
			alias = providerID
		}
		off := disabled[alias]
		for _, modelID := range providers.GetProviderModels(providerID) {
			live := true
			if _, isOff := off[modelID]; isOff {
				live = false
			}
			out = append(out, smart.Candidate{
				ID:      alias + "/" + modelID,
				Bare:    modelID,
				AltID:   providerID + "/" + modelID,
				Kind:    registryModelKind(providerID, modelID),
				Addable: live,
				Live:    live,
			})
		}
	}

	custom, err := h.Repo.GetKVScope("customModels")
	if err != nil {
		return nil, fmt.Errorf("smart candidates: custom models: %w", err)
	}
	for key, raw := range custom {
		alias, modelID, mtype := splitCustomModelKey(key)
		if modelID == "" {
			continue
		}
		var entry struct {
			ProviderAlias string `json:"providerAlias"`
			ID            string `json:"id"`
		}
		if err := json.Unmarshal([]byte(raw), &entry); err == nil {
			if entry.ID != "" {
				modelID = entry.ID
			}
			if entry.ProviderAlias != "" {
				alias = entry.ProviderAlias
			}
		}
		if alias == "" {
			continue
		}
		// A node's rows are keyed by its id; the addressable spelling is the
		// display prefix. Normalize so the candidate carries the spelling the
		// rules and the resolver agree on, and keep the node-id spelling as the
		// AltID so a member written that way is never pruned for it.
		nodeID := alias
		if prefix, ok := nodeIDToPrefix[alias]; ok {
			alias = prefix
		} else if !knownAlias[alias] {
			// An alias that resolves to nothing: the node was deleted and its
			// custom-model rows were left behind. The model is not routable,
			// so it is not live and a rule must not keep it in a combo.
			continue
		}
		live := true
		// The dashboard writes disabledModels under the same storage alias the
		// custom rows use — node id for a node, alias otherwise — and /v1/models
		// honours both spellings, so the rules do too.
		if _, isOff := disabled[alias][modelID]; isOff {
			live = false
		}
		if _, isOff := disabled[nodeID][modelID]; isOff {
			live = false
		}
		out = append(out, smart.Candidate{
			ID:      alias + "/" + modelID,
			Bare:    modelID,
			AltID:   lo.Ternary(nodeID != alias, nodeID+"/"+modelID, ""),
			Kind:    customModelKind(mtype),
			Addable: live && aliasReachable(alias, active, prefixToNode),
			Live:    live,
		})
	}
	// The synced model-intelligence scores (issue #2678) ride the
	// candidates so the auto-picked order can rank by them; one batched
	// read per reconcile pass. A failed or empty read leaves every
	// candidate unscored and the ordering unchanged.
	if scores, err := h.Repo.GetIntelligenceScores(ctx, modelintel.CategoryDefault); err != nil {
		log.Warn("smart", "intelligence scores unavailable, auto-picked order stays alphabetical", "error", err.Error())
	} else if len(scores) > 0 {
		index := modelintel.ScoreIndex(scores)
		for i := range out {
			if score, ok := modelintel.MatchScore(index, out[i].Bare); ok {
				out[i].Score, out[i].Scored = score, true
				continue
			}
			// A bare id that matched nothing may still match under its
			// qualified spelling (custom rows key on node ids).
			if score, ok := modelintel.MatchScore(index, out[i].ID); ok {
				out[i].Score, out[i].Scored = score, true
			}
		}
	}
	return out, nil
}

func registryModelKind(providerID, modelID string) string {
	if kind := providers.GetProviderModelKind(providerID, modelID); kind != "" {
		return kind
	}
	if isEmbeddingModel(modelID) {
		return "embedding"
	}
	return smart.KindLLM
}

func customModelKind(mtype string) string {
	kind := strings.ToLower(strings.TrimSpace(mtype))
	switch kind {
	case "", "llm", "chat":
		return smart.KindLLM
	default:
		return kind
	}
}

func splitCustomModelKey(key string) (alias, modelID, mtype string) {
	parts := strings.Split(key, "|")
	switch len(parts) {
	case 3:
		return parts[0], parts[1], parts[2]
	case 2:
		return parts[0], parts[1], "llm"
	default:
		return "", key, "llm"
	}
}

func aliasReachable(alias string, active map[string]bool, prefixToNode map[string]string) bool {
	if nodeID, ok := prefixToNode[alias]; ok {
		return active[nodeID]
	}
	if providerID, ok := providers.ProviderAliasMap[alias]; ok {
		return active[providerID]
	}
	return active[alias]
}

func writeSmartRuleError(w http.ResponseWriter, code, detail string) {
	handlerutil.WriteJSON(w, http.StatusBadRequest, map[string]any{
		"error":   detail,
		"code":    code,
		"details": detail,
	})
}

func readJSONBody(r *http.Request) (map[string]any, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Body.Close() }()
	if strings.TrimSpace(string(body)) == "" {
		return map[string]any{}, nil
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func stringDiff(before, after []string) (added, removed []string) {
	for _, id := range after {
		if !slices.Contains(before, id) {
			added = append(added, id)
		}
	}
	for _, id := range before {
		if !slices.Contains(after, id) {
			removed = append(removed, id)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	return added, removed
}
