package chat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/providers"
)

// NormalizeComboWeights validates and normalizes weights for the given model list.
// Missing models default to weight 1.
// Weights are clamped to [0, 1000].
// Returns nil if rawWeights is empty, all models have weight 1, or no model has weight > 0.
func NormalizeComboWeights(models []string, rawWeights map[string]int) map[string]int {
	if len(models) == 0 || len(rawWeights) == 0 {
		return nil
	}

	weights := make(map[string]int, len(models))
	hasPositive := false
	allOne := true

	for _, m := range models {
		w, ok := rawWeights[m]
		if !ok {
			w = 1
		} else {
			if w < 0 {
				w = 0
			} else if w > 1000 {
				w = 1000
			}
		}
		weights[m] = w
		if w > 0 {
			hasPositive = true
		}
		if w != 1 {
			allOne = false
		}
	}

	if !hasPositive || allOne {
		return nil
	}
	return weights
}

func (h *ChatHandler) resolveComboWeights(ctx context.Context, comboName string, explicitWeights ...map[string]int) map[string]int {
	if len(explicitWeights) > 0 && explicitWeights[0] != nil {
		return explicitWeights[0]
	}
	if comboName == "" || h.Repo == nil {
		return nil
	}

	// 1. Settings comboStrategies[comboName].weights
	if settings := h.settingsForRequest(ctx); settings != nil {
		if cs, ok := settings.ComboStrategies[comboName]; ok && len(cs.Weights) > 0 {
			return cs.Weights
		}
	}

	// 2. combo.Models in DB
	if combo, err := h.Repo.GetComboByNameForRequest(ctx, comboName); err == nil && combo != nil {
		if weights := combo.ModelWeights(); len(weights) > 0 {
			return weights
		}
	}

	return nil
}

func advanceWeightedRotation(
	state *comboStickyState,
	models []string,
	weights map[string]int,
	stickyLimit int,
	newTurn bool,
	comboModels []string,
) []string {
	if stickyLimit <= 0 {
		stickyLimit = 1
	}

	seatPool := models
	if len(comboModels) > 0 {
		seatPool = comboModels
	}

	seats := make([]string, 0, len(seatPool))
	for _, m := range seatPool {
		if weights[m] > 0 {
			seats = append(seats, m)
		}
	}
	if len(seats) == 0 {
		out := make([]string, len(models))
		copy(out, models)
		return out
	}

	var sigBuilder strings.Builder
	for i, m := range seats {
		if i > 0 {
			sigBuilder.WriteByte('|')
		}
		sigBuilder.WriteString(m)
	}
	sigBuilder.WriteString("::")
	for i, m := range seats {
		if i > 0 {
			sigBuilder.WriteByte(',')
		}
		sigBuilder.WriteString(strconv.Itoa(weights[m]))
	}
	sig := sigBuilder.String()

	if state.Sig != sig || state.CurrentWeights == nil {
		state.Sig = sig
		state.CurrentWeights = make(map[string]int, len(seats))
		state.LastSeat = ""
		state.ConsecutiveUseCount = 0
		state.ServingRotated = nil
	}

	total := 0
	for _, m := range seats {
		total += weights[m]
	}

	var head string
	if !newTurn && state.LastSeat != "" && slices.Contains(seats, state.LastSeat) {
		if len(state.ServingRotated) > 0 {
			return slices.Clone(state.ServingRotated)
		}
		head = state.LastSeat
	} else if state.LastSeat != "" && state.ConsecutiveUseCount < stickyLimit && slices.Contains(seats, state.LastSeat) {
		head = state.LastSeat
		state.ConsecutiveUseCount++
	} else {
		for _, m := range seats {
			state.CurrentWeights[m] += weights[m]
		}
		head = seats[0]
		for _, m := range seats {
			if state.CurrentWeights[m] > state.CurrentWeights[head] {
				head = m
			}
		}
		state.CurrentWeights[head] -= total
		state.LastSeat = head
		state.ConsecutiveUseCount = 1
	}

	rotated := orderSeatsByWeights(models, weights, state.CurrentWeights, head)
	state.ServingRotated = rotated
	return rotated
}

func orderSeatsByWeights(models []string, weights map[string]int, currentWeights map[string]int, head string) []string {
	score := func(m string) int {
		return currentWeights[m] + weights[m]
	}

	modelIndex := make(map[string]int, len(models))
	for i, m := range models {
		modelIndex[m] = i
	}

	var ranked []string
	var excluded []string
	for _, m := range models {
		if weights[m] > 0 {
			ranked = append(ranked, m)
		} else {
			excluded = append(excluded, m)
		}
	}

	sort.SliceStable(ranked, func(i, j int) bool {
		a, b := ranked[i], ranked[j]
		if a == head {
			return true
		}
		if b == head {
			return false
		}
		scoreA := score(a)
		scoreB := score(b)
		if scoreA != scoreB {
			return scoreA > scoreB
		}
		return modelIndex[a] < modelIndex[b]
	})

	result := make([]string, 0, len(models))
	result = append(result, ranked...)
	result = append(result, excluded...)
	return result
}

// ApplyComboStrategy rotates the array of models based on the selected strategy.
// Supports optional explicit weights map for weighted round-robin.
// It treats every call as a new turn (backward-compatible wrapper).
func (h *ChatHandler) ApplyComboStrategy(ctx context.Context, strategy string, models []string, comboName string, stickyLimit int, weights ...map[string]int) []string {
	var w map[string]int
	if len(weights) > 0 {
		w = weights[0]
	}
	return h.applyComboStrategy(ctx, strategy, models, comboName, stickyLimit, true, w)
}

// ApplyComboStrategyWeighted rotates models using weighted round-robin with explicit weights.
func (h *ChatHandler) ApplyComboStrategyWeighted(ctx context.Context, strategy string, models []string, comboName string, stickyLimit int, weights map[string]int) []string {
	return h.applyComboStrategy(ctx, strategy, models, comboName, stickyLimit, true, weights)
}

// applyComboStrategy is ApplyComboStrategy with turn awareness: the rotation
// index advances only on a new turn (newTurn=true), so a mid-turn tool-use
// sequence stays on the same provider/model.
func (h *ChatHandler) applyComboStrategy(ctx context.Context, strategy string, models []string, comboName string, stickyLimit int, newTurn bool, explicitWeights ...map[string]int) []string {
	return h.applyComboStrategyWithSeats(ctx, strategy, models, comboName, stickyLimit, newTurn, nil, explicitWeights...)
}

func (h *ChatHandler) applyComboStrategyWithSeats(ctx context.Context, strategy string, models []string, comboName string, stickyLimit int, newTurn bool, comboOwnModels []string, explicitWeights ...map[string]int) []string {
	return h.applyComboStrategyForConversation(ctx, strategy, models, comboName, stickyLimit, newTurn, "", comboOwnModels, explicitWeights...)
}

// conversationFingerprint identifies a conversation across its turns.
//
// Claude Code sends the conversation's own session id in metadata.user_id
// (the cloak's JSON object, or a bare "claude:"-prefixed id). That id is
// written once and never changes as the history grows, so when the body
// carries one it is the anchor. An agentic client's FIRST user message is
// not: tool results and <system-reminder> blocks ride along and are rewritten
// every turn, so hashing the raw content mints a new key per turn and the
// per-conversation pin never engages — the exact failure behind the free-pi
// ownership 403s on Claude Code deep-research runs. Without a metadata id,
// only the client's own typed text (plainUserText) is hashed, with the raw
// content as the fallback for turns carrying no typed text (image-only).
//
// Providers that bind a conversation to the account that opened it refuse a
// later turn arriving from a different account, so the rotation state has to
// be keyed by something stable for the conversation's life.
//
// Returns "" when the body carries neither a metadata session nor a user
// message, which leaves the caller on the per-combo key rather than inventing
// an identity.
func conversationFingerprint(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	if sid := claudeSessionIDFromBody(body); sid != "" {
		sum := sha256.Sum256([]byte("claude-session:" + sid))
		return "cs:" + hex.EncodeToString(sum[:16])
	}
	var req struct {
		Messages []struct {
			Role    string         `json:"role"`
			Content jsontext.Value `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return ""
	}
	for _, m := range req.Messages {
		if m.Role != "user" || len(m.Content) == 0 {
			continue
		}
		if text := plainUserText(m.Content); text != "" {
			sum := sha256.Sum256([]byte(text))
			return hex.EncodeToString(sum[:16])
		}
		sum := sha256.Sum256(m.Content)
		return hex.EncodeToString(sum[:16])
	}
	return ""
}

// withConversationSession lifts a stable conversation identity into the
// request's session slot when the client carried none (no session header and
// no Claude metadata session) and the resolved target binds conversations to
// accounts.
//
// Session affinity — the picker and both fallback loops — keys on this slot
// alone, so a client like Kilo Code, which sends neither header identity on
// the Messages lane, rotated accounts between turns and every later turn was
// refused by the account that did not open it. The combo seat pin already
// used conversationFingerprint; the account pin now reads the same identity.
// Gated on the registry's BindsConversations declaration so no other
// provider's session semantics change.
func withConversationSession(ctx context.Context, modelInfo *ModelInfo, body []byte) context.Context {
	if ctx == nil || modelInfo == nil || handlerutil.GetSessionID(ctx) != "" {
		return ctx
	}
	binds := providers.BindsConversations(modelInfo.Provider)
	if !binds && len(modelInfo.ComboModels) > 0 {
		binds = comboBindsConversations(modelInfo.ComboModels)
	}
	if !binds {
		return ctx
	}
	if fp := conversationFingerprint(body); fp != "" {
		return handlerutil.WithSessionID(ctx, fp)
	}
	return ctx
}

// plainUserText returns the client's own words in a user message: a plain
// string, or the text blocks of a content array with tool_result blocks and
// <system-reminder> blocks skipped. Tool results and reminders are injected
// by the harness and change every turn, so including them would re-key the
// conversation each request; the typed text the human wrote does not change.
// An array with no typed text returns "" and the caller hashes the raw
// content instead, preserving the old behaviour for image-only turns.
func plainUserText(content jsontext.Value) string {
	var s string
	if err := json.Unmarshal(content, &s); err == nil {
		if strings.TrimSpace(s) == "" {
			return ""
		}
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(content, &parts); err != nil {
		return ""
	}
	var b strings.Builder
	for _, p := range parts {
		if p.Type != "text" && p.Type != "" {
			continue
		}
		text := strings.TrimSpace(p.Text)
		if text == "" || strings.HasPrefix(text, "<system-reminder>") {
			continue
		}
		b.WriteString(text)
		b.WriteByte('\n')
	}
	return strings.TrimSpace(b.String())
}

// applyComboStrategyForConversation is applyComboStrategyWithSeats with the
// rotation state scoped to one conversation.
//
// convKey "" keeps the per-combo behaviour the callers had before; a non-empty
// key gives each conversation its own rotation cursor, so a conversation stays
// on the seat that opened it while round-robin still spreads NEW conversations
// across seats. Without that, sticky=1 advances on every request and turn 2 of a
// conversation lands on a different account — which a provider that binds
// conversations to accounts rejects outright.
func (h *ChatHandler) applyComboStrategyForConversation(ctx context.Context, strategy string, models []string, comboName string, stickyLimit int, newTurn bool, convKey string, comboOwnModels []string, explicitWeights ...map[string]int) []string {
	if len(models) <= 1 {
		return models
	}

	switch strategy {
	case "round-robin", "roundrobin":
		if stickyLimit <= 0 {
			stickyLimit = 1
		}
		fallthrough
	case "sticky":
		if stickyLimit <= 0 {
			stickyLimit = 1
		}
		h.stickyMu.Lock()
		defer h.stickyMu.Unlock()
		if h.stickyState == nil {
			h.stickyState = make(map[string]*comboStickyState)
		}

		key := comboName
		if key == "" {
			key = "__default__"
		}
		if convKey != "" {
			key += "\x00" + convKey
		}
		state, exists := h.stickyState[key]
		if !exists {
			h.pruneComboStickyLocked()
			state = &comboStickyState{Index: 0, ConsecutiveUseCount: 0}
			h.stickyState[key] = state
		}
		state.LastUsed = time.Now()

		// A conversation-bound provider refuses a later turn arriving from a
		// different account, so the conversation's seat is PINNED rather than
		// counted: every request of this conversation reuses the seat that
		// opened it, and round-robin still spreads new conversations across
		// seats. Without this, sticky=1 advances on the next request and turn 2
		// lands on another account — which is exactly what upstream refuses.
		if convKey != "" && comboBindsConversations(models) {
			newTurn = false
		}

		resolvedWeights := h.resolveComboWeights(ctx, comboName, explicitWeights...)
		normWeights := NormalizeComboWeights(models, resolvedWeights)
		if normWeights != nil {
			return advanceWeightedRotation(state, models, normWeights, stickyLimit, newTurn, comboOwnModels)
		}

		if state.Sig != "" {
			state.Sig = ""
			state.CurrentWeights = nil
			state.LastSeat = ""
			state.ServingRotated = nil
		}

		// The model owning this turn. A new turn starts from the rotation
		// pointer; a mid-turn request reuses the model serving the turn even
		// after the pointer has advanced for the next turn.
		//
		// The pointer lives in the combo's initial configured target space, not
		// in the list this turn can serve: a seat that capability or affinity
		// filtering dropped still occupies its rotation slot, so filtering a
		// seat out for one turn no longer skips it for good.
		if len(state.Space) == 0 {
			state.Space = slices.Clone(comboOwnModels)
		}
		if len(state.Space) == 0 {
			state.Space = slices.Clone(models)
		}
		// Advance the pointer at the turn boundary, then read it: `Index` is
		// always the seat the next turn starts from.
		if !newTurn && slices.Equal(state.Models, models) && state.ServingIndex < len(models) {
			rotated := make([]string, len(models))
			for i := range models {
				rotated[i] = models[(state.ServingIndex+i)%len(models)]
			}
			return rotated
		}
		state.Models = slices.Clone(models)

		// Sticky serves the scheduled seat for stickyLimit turns, then
		// advances. True round-robin (stickyLimit<=1) advances every turn.
		if newTurn {
			state.ConsecutiveUseCount++
			if state.ConsecutiveUseCount > stickyLimit {
				state.Index = (state.Index + 1) % len(state.Space)
				state.ConsecutiveUseCount = 1
			}
		}
		scheduled := state.Index % len(state.Space)

		// Map the scheduled seat onto this turn's list: the seat itself, or the
		// first seat after it when a filter dropped it.
		servingIndex := slices.Index(models, state.Space[scheduled])
		if servingIndex < 0 {
			for at := scheduled + 1; servingIndex < 0 && at < scheduled+len(state.Space); at++ {
				servingIndex = slices.Index(models, state.Space[at%len(state.Space)])
			}
		}
		if servingIndex < 0 {
			servingIndex = 0
		}
		state.ServingIndex = servingIndex

		rotated := make([]string, len(models))
		for i := range models {
			rotated[i] = models[(servingIndex+i)%len(models)]
		}

		return rotated
	case "cascade":
		// Escalation is the combo loop's own failure path; cascade's job is
		// only to start that walk at the cheapest member. See
		// OrderModelsByCascade.
		return OrderModelsByCascade(models)
	case "lkgp":
		// Last-known-good: the member that led the previous order tries first.
		return h.orderLkgp(orderStateKey(comboName, convKey), models)
	case "least-used":
		// Spread the chain: the least scheduled member leads.
		return h.orderLeastUsed(orderStateKey(comboName, convKey), models)
	case "usage-based":
		// Least consumed, not least scheduled: rank by the usage the
		// ledger actually recorded. See orderUsageBased.
		return h.orderUsageBased(ctx, models)
	case "random":
		return orderRandom(models)
	case "strict-random":
		// Deal from a shuffled deck: every member leads once before repeats.
		return h.orderStrictRandom(orderStateKey(comboName, convKey), models)
	case "pace", "smart":
		return h.orderByWindow(strategy, orderStateKey(comboName, convKey), models)
	case "capacity":
		fallthrough
	default:
		out := make([]string, len(models))
		copy(out, models)
		return out
	}
}
