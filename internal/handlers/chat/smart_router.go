package chat

import (
	"context"
	json "encoding/json/v2"
	"strings"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
)

// Smart Router (System One) combo strategy, ported from upstream
// open-sse/services/systemoneRouter.js + src/sse/services/systemoneRouter.js
// (f3f86fdd, #4975): a decision model evaluates the request before dispatch
// and orders the combo's models by its choice, with per-session stickiness so
// later turns reuse the provider holding the warm prompt cache. Everything
// here fails open: any evaluation problem leaves the combo's own ordering in
// place, so a broken router model can never take the combo down.

const (
	// smartRouterDefaultModel is the free OpenCode System One model upstream
	// defaults to when a combo configures none.
	smartRouterDefaultModel = "oc/jev-1.13-free"
	// smartRouterTimeout bounds one evaluation; past it the strategy falls
	// back to the combo's own ordering rather than stalling the turn.
	smartRouterTimeout = 8 * time.Second
	// smartMaxStateChars caps the prompt text sent to the classifier.
	smartMaxStateChars = 2000
	// smartStickyTTL is how long a session's pinned model survives idle.
	smartStickyTTL = 2 * time.Hour
	// smartMaxStickySessions bounds the sticky store; at the ceiling the
	// oldest quarter is dropped (upstream pruneStickyComboSessions).
	smartMaxStickySessions = 5000
	// smartDefaultThreshold is the Smart Switch confidence floor.
	smartDefaultThreshold = 0.8
)

// smartChoice is one parsed System One routing decision.
type smartChoice struct {
	Choice        string
	Confidence    *float64
	Probabilities map[string]float64
}

// smartRouteState rides the request context so the combo failure loop can
// clear a pinned model that just failed, without threading the smart fields
// through every signature between dispatch and the per-entry error path.
type smartRouteState struct {
	comboName   string
	sessionID   string
	activeModel string
	// via names the decision that produced activeModel (strict-lock,
	// smart-switch, retained, below-threshold, smart-choice) and confidence is
	// the System One score recorded for it — the routing decision's own
	// numbers, persisted with the request for the explain API (#2709).
	via        string
	confidence float64
}

type smartRouteStateKey struct{}

// extractSmartPromptState pulls the latest user turn out of a request body
// (messages[] or input[] or a string prompt), truncated to the classifier
// cap. Upstream extractPromptState.
func extractSmartPromptState(body []byte) string {
	var raw map[string]any
	if json.Unmarshal(body, &raw) != nil || raw == nil {
		return ""
	}
	if messages, ok := raw["messages"].([]any); ok && len(messages) > 0 {
		for i := len(messages) - 1; i >= 0; i-- {
			msg, _ := messages[i].(map[string]any)
			if msg == nil {
				continue
			}
			role, _ := msg["role"].(string)
			if role == "user" || !hasRoleAndNoContent(msg) {
				if text := smartTextOf(msg["content"]); strings.TrimSpace(text) != "" {
					return truncateSmartState(text)
				}
			}
		}
		return truncateSmartState(smartTextOf(lastSmartMessageContent(messages)))
	}
	if input, ok := raw["input"].([]any); ok && len(input) > 0 {
		for i := len(input) - 1; i >= 0; i-- {
			msg, _ := input[i].(map[string]any)
			if msg == nil {
				continue
			}
			if t, _ := msg["type"].(string); t == "message" {
				if text := smartTextOf(msg["content"]); strings.TrimSpace(text) != "" {
					return truncateSmartState(text)
				}
			}
		}
		return truncateSmartState(smartTextOf(lastSmartMessageContent(input)))
	}
	if s, ok := raw["prompt"].(string); ok && strings.TrimSpace(s) != "" {
		return truncateSmartState(s)
	}
	if s, ok := raw["input"].(string); ok && strings.TrimSpace(s) != "" {
		return truncateSmartState(s)
	}
	return ""
}

func hasRoleAndNoContent(msg map[string]any) bool {
	role, _ := msg["role"].(string)
	return role != "" && msg["content"] == nil
}

func lastSmartMessageContent(messages []any) any {
	if msg, _ := messages[len(messages)-1].(map[string]any); msg != nil {
		if c, ok := msg["content"]; ok {
			return c
		}
		return msg["text"]
	}
	return nil
}

func smartTextOf(content any) string {
	switch v := content.(type) {
	case string:
		return v
	case []any:
		parts := make([]string, 0, len(v))
		for _, part := range v {
			switch p := part.(type) {
			case string:
				parts = append(parts, p)
			case map[string]any:
				if t, _ := p["type"].(string); t == "text" || t == "input_text" || t == "output_text" {
					if text, ok := p["text"].(string); ok {
						parts = append(parts, text)
					}
				}
			}
		}
		return strings.Join(parts, " ")
	default:
		return ""
	}
}

func truncateSmartState(text string) string {
	text = strings.TrimSpace(text)
	if len(text) > smartMaxStateChars {
		return text[:smartMaxStateChars]
	}
	return text
}

// buildSmartCriteria mirrors upstream buildChoiceCriteria: the combo's model
// ids are the choice keys, with null descriptions so System One leans on its
// own knowledge of the models.
func buildSmartCriteria(models []string) map[string]any {
	criteria := make(map[string]any, len(models))
	for _, m := range models {
		if trimmed := strings.TrimSpace(m); trimmed != "" {
			criteria[trimmed] = nil
		}
	}
	return criteria
}

// parseSmartRouteAnswer reads the upstream answers.route object. A missing or
// empty choice is not a decision; confidence and probabilities are optional.
func parseSmartRouteAnswer(raw []byte) *smartChoice {
	var payload struct {
		Answers struct {
			Route struct {
				Choice        string         `json:"choice"`
				Confidence    *float64       `json:"confidence"`
				Probabilities map[string]any `json:"probabilities"`
			} `json:"route"`
		} `json:"answers"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return nil
	}
	choice := strings.TrimSpace(payload.Answers.Route.Choice)
	if choice == "" {
		return nil
	}
	out := &smartChoice{Choice: choice, Confidence: payload.Answers.Route.Confidence}
	if probs := payload.Answers.Route.Probabilities; len(probs) > 0 {
		out.Probabilities = make(map[string]float64, len(probs))
		for k, v := range probs {
			if n, ok := v.(float64); ok {
				out.Probabilities[k] = n
			}
		}
	}
	return out
}

// orderModelsBySmartChoice puts the chosen model first and orders the rest by
// their probabilities descending; models without a probability keep their
// relative order at the end. A choice outside the combo changes nothing.
func orderModelsBySmartChoice(models []string, choice *smartChoice) []string {
	out := make([]string, len(models))
	copy(out, models)
	if len(out) <= 1 || choice == nil {
		return out
	}
	if !containsString(out, choice.Choice) {
		return out
	}
	others := make([]string, 0, len(out)-1)
	for _, m := range out {
		if m != choice.Choice {
			others = append(others, m)
		}
	}
	if len(choice.Probabilities) > 0 {
		// Insertion sort by probability descending: the lists are tiny (combo
		// membership) and the tie must keep the original relative order,
		// which sort.Slice does not guarantee.
		for i := 1; i < len(others); i++ {
			for j := i; j > 0 && choice.Probabilities[others[j]] > choice.Probabilities[others[j-1]]; j-- {
				others[j], others[j-1] = others[j-1], others[j]
			}
		}
	}
	return append([]string{choice.Choice}, others...)
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// smartSwitchThreshold resolves the confidence floor for the configured
// policy (upstream handleComboChat's switchThreshold ladder).
func smartSwitchThreshold(cfg db.ComboStrategy) float64 {
	policy := strings.ToLower(strings.TrimSpace(cfg.SmartPolicy))
	threshold := 0.0
	if cfg.ConfidenceThreshold != nil {
		threshold = *cfg.ConfidenceThreshold
	}
	switch {
	case policy == "custom":
		if threshold > 0 {
			return threshold
		}
	case policy == "smart-switch-70":
		return 0.7
	case policy == "smart-switch-90":
		return 0.9
	case strings.HasPrefix(policy, "smart-switch") || policy == "smart" || policy == "":
		if threshold > 0 {
			return threshold
		}
	}
	return smartDefaultThreshold
}

// resolveSmartChoice asks the configured System One model to pick the best
// combo member for this request. It never fails the turn: any problem
// (missing credentials, timeout, unparseable answer) returns nil and the
// strategy falls back to the combo's own ordering. Port of upstream
// resolveSmartChoice.
func (h *ChatHandler) resolveSmartChoice(ctx context.Context, body []byte, models []string, routerModel string) *smartChoice {
	if len(models) <= 1 {
		return nil
	}
	target := strings.TrimSpace(routerModel)
	if target == "" {
		target = smartRouterDefaultModel
	}
	state := extractSmartPromptState(body)
	if state == "" {
		return nil
	}
	criteria := buildSmartCriteria(models)
	if len(criteria) == 0 {
		return nil
	}
	choice, err := h.querySystemOneRouter(ctx, target, state, criteria)
	if err != nil || choice == nil {
		return nil
	}
	return choice
}

// applySmartRouting orders a combo's models for the smart strategy and
// returns a context carrying the routing state the failure loop reads. Port
// of the smart branch of upstream handleComboChat: a pinned session model is
// reused (Strict Lock without an evaluation; Smart Switch re-evaluated and
// only switched above the confidence floor), and a fresh or per-turn session
// is ordered by the System One choice. Every failure path keeps the combo's
// own ordering.
func (h *ChatHandler) applySmartRouting(ctx context.Context, body []byte, comboModels []string, comboName string) (context.Context, []string) {
	models := make([]string, len(comboModels))
	copy(models, comboModels)
	if len(models) <= 1 {
		return ctx, models
	}

	cfg := db.ComboStrategy{}
	if settings := h.settingsForRequest(ctx); settings != nil {
		if saved, ok := settings.ComboStrategies[comboName]; ok {
			cfg = saved
		}
	}
	policy := strings.ToLower(strings.TrimSpace(cfg.SmartPolicy))
	if policy == "" {
		policy = "smart"
	}
	sessionSticky := true
	if cfg.SessionSticky != nil {
		sessionSticky = *cfg.SessionSticky
	}
	isPerTurn := policy == "per-turn" || !sessionSticky
	isStrict := policy == "strict"
	threshold := smartSwitchThreshold(cfg)
	sessionID := handlerutil.GetSessionID(ctx)

	var activeModel string
	if !isPerTurn && sessionID != "" {
		activeModel = h.getSmartStickyModel(comboName, sessionID, models)
	}

	pinFirst := func(model string) []string {
		ordered := make([]string, 0, len(models))
		ordered = append(ordered, model)
		for _, m := range models {
			if m != model {
				ordered = append(ordered, m)
			}
		}
		return ordered
	}

	if activeModel != "" && isStrict {
		// Strict Lock: reuse the pinned model without an evaluation.
		log.Info("combo", "smart-router [strict] locked session", "session", sessionID, "model", activeModel)
		return withSmartRouteState(ctx, &smartRouteState{comboName: comboName, sessionID: sessionID, activeModel: activeModel, via: "strict-lock"}), pinFirst(activeModel)
	}

	if activeModel != "" {
		// Smart Switch: re-evaluate, and switch only above the floor.
		if choice := h.resolveSmartChoice(ctx, body, models, cfg.RouterModel); choice != nil {
			conf := -1.0
			if choice.Confidence != nil {
				conf = *choice.Confidence
			}
			if choice.Choice != activeModel && containsString(models, choice.Choice) && conf >= threshold {
				log.Info("combo", "smart-router [smart-switch] task changed", "from", activeModel, "to", choice.Choice, "confidence", conf, "threshold", threshold)
				h.setSmartStickyModel(comboName, sessionID, choice.Choice)
				return withSmartRouteState(ctx, &smartRouteState{comboName: comboName, sessionID: sessionID, activeModel: choice.Choice, via: "smart-switch", confidence: conf}), orderModelsBySmartChoice(models, choice)
			}
		}
		// Below the floor, on no decision, or on error: keep the warm cache.
		log.Info("combo", "smart-router [smart-switch] retained model", "model", activeModel)
		return withSmartRouteState(ctx, &smartRouteState{comboName: comboName, sessionID: sessionID, activeModel: activeModel, via: "retained"}), pinFirst(activeModel)
	}

	// Turn 1 or per-turn: evaluate and order by the choice.
	choice := h.resolveSmartChoice(ctx, body, models, cfg.RouterModel)
	if choice == nil || !containsString(models, choice.Choice) {
		log.Info("combo", "smart-router no decision, fallback to order", "combo", comboName)
		return ctx, models
	}
	conf := -1.0
	if choice.Confidence != nil {
		conf = *choice.Confidence
	}
	if threshold > 0 && conf >= 0 && conf < threshold {
		log.Info("combo", "smart-router confidence below threshold", "confidence", conf, "threshold", threshold)
		return withSmartRouteState(ctx, &smartRouteState{comboName: comboName, sessionID: sessionID, activeModel: choice.Choice, via: "below-threshold", confidence: conf}), models
	}
	log.Info("combo", "smart-router selected", "model", choice.Choice, "confidence", conf)
	if !isPerTurn && sessionID != "" {
		h.setSmartStickyModel(comboName, sessionID, choice.Choice)
	}
	return withSmartRouteState(ctx, &smartRouteState{comboName: comboName, sessionID: sessionID, activeModel: choice.Choice, via: "smart-choice", confidence: conf}), orderModelsBySmartChoice(models, choice)
}

// withSmartRouteState attaches the smart routing state to the context.
func withSmartRouteState(ctx context.Context, state *smartRouteState) context.Context {
	return context.WithValue(ctx, smartRouteStateKey{}, state)
}

// smartRouteStateFrom returns the request's smart routing state, nil when the
// smart strategy made no decision for this request.
func smartRouteStateFrom(ctx context.Context) *smartRouteState {
	if ctx == nil {
		return nil
	}
	state, _ := ctx.Value(smartRouteStateKey{}).(*smartRouteState)
	return state
}
