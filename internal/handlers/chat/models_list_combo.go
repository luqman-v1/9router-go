package chat

import (
	"context"
	"strings"

	json "encoding/json/v2"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/models"
	"9router/proxy/internal/pricing"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/thinking"
)

// comboIndex is the per-request combo catalogue shared by appendCombos and the
// seat walk. Reading one combo used to be a DB round trip, so a single combo
// listing issued several of them (one per seat, plus a settings read inside
// each) and a cyclic definition turned that into an unbounded query loop.
type comboIndex map[string][]string

// loadComboIndex reads every combo's seat list once. Rows whose models column
// is not a JSON array contribute no entry: they carry no seats to publish.
func loadComboIndex(combos []*models.Combo) comboIndex {
	index := make(comboIndex, len(combos))
	for _, combo := range combos {
		if combo == nil || combo.Name == "" {
			continue
		}
		var seats []string
		if json.Unmarshal([]byte(combo.Models), &seats) != nil {
			continue
		}
		normalizeWebComboSeats(combo.Kind, seats)
		index[combo.Name] = seats
	}
	return index
}

// webSeatSuffixes are the seat suffixes the dashboard uses for the webSearch /
// webFetch entries it publishes on a provider (web/src/lib/mediaTypes.ts and
// upstream src/app/api/v1/models/route.js, which appends `<alias>/search` and
// `<alias>/fetch`). Such a seat is a web tool, not a chat model: it carries no
// window of its own, and letting one vote on the minimum would publish the
// capability floor as if the whole combo had it.
var webSeatSuffixes = [...]string{"/search", "/fetch"}

// isNonLLMComboSeat reports whether a seat names a web search / fetch endpoint
// rather than a chat model. Mirrors the non-LLM filter /v1/models already
// applies per provider entry (isLLMModelEntry), which upstream's comboSeatLimits
// has no equivalent of and which therefore folds the floor into a web seat.
func isNonLLMComboSeat(seat string) bool {
	slash := strings.IndexByte(seat, '/')
	if slash <= 0 {
		return false
	}
	for _, suffix := range webSeatSuffixes {
		if strings.EqualFold(seat[slash:], suffix) {
			return true
		}
	}
	return false
}

// comboSeatCapabilities resolves one concrete "provider/model" seat to its
// capability block, mirroring upstream comboSeatCapabilities: the seat's
// prefix is a UI alias, and the tables are keyed by provider id, so the alias
// is mapped first.
func (h *ChatHandler) comboSeatCapabilities(seat string, connMap ...map[string]*ModelInfo) providers.CapabilitiesDetail {
	var cm map[string]*ModelInfo
	if len(connMap) > 0 {
		cm = connMap[0]
	}
	providerID, modelID := "", seat
	if info := h.resolveModelEntryGuarded(context.TODO(), seat, nil, cm); info != nil {
		providerID, modelID = info.Provider, info.Model
	} else if slash := strings.IndexByte(seat, '/'); slash > 0 {
		prefix := seat[:slash]
		modelID = seat[slash+1:]
		providerID = providers.ResolveAlias(prefix)
	}
	// Strip a trailing thinking suffix like "(max)" before the capability
	// lookup: the tables are keyed by the bare model id, and a suffixed seat
	// would resolve to the floor capability instead of the model's own block.
	modelID = thinking.StripSuffix(modelID)
	return providers.GetCapabilitiesDetailForModel(providerID, modelID)
}

// comboSeatLimits walks a combo's whole seat tree and returns the context
// window and max output the combo advertises. "min" (the default, the unset
// mode) narrows to the smallest seat window so the combo only promises what
// every seat agrees on; "max" advertises the widest seat window so a fallback
// chain that fails past a small-window seat can still advertise its full
// window; "custom" advertises the operator-declared ContextWindow when set,
// otherwise falling back to min.
//
// A seat that is itself a combo name contributes its own leaves' result, and
// cycles are cut: a name already on the walk contributes nothing, which bounds
// a self-referencing combo (upstream's `visiting` set).
func (h *ChatHandler) comboSeatLimits(index comboIndex, comboName string, settings *db.SettingsData, connMap ...map[string]*ModelInfo) (contextWindow, maxOutput int) {
	var cm map[string]*ModelInfo
	if len(connMap) > 0 {
		cm = connMap[0]
	}
	visiting := make(map[string]bool, 4)
	visiting[comboName] = true
	minWindow, maxWindow, maxOut := h.comboSeatWindowRange(index, index[comboName], visiting, settings, cm)
	cs := comboStrategyFor(settings, comboName)
	return resolveComboContextWindow(cs.ContextWindowMode, cs.ContextWindow, minWindow, maxWindow), maxOut
}

// resolveComboContextWindow picks the window a combo advertises from its
// stored mode and the range its seats span. It mirrors upstream's
// resolveComboContextWindow (src/lib/db/repos/combosRepo.js): "custom" wins
// with a positive stored value, "max" advertises the widest seat, and
// everything else (including an unset mode) advertises the narrowest.
func resolveComboContextWindow(mode string, custom, minWindow, maxWindow int) int {
	if mode == db.ComboWindowModeCustom && custom > 0 {
		return custom
	}
	if mode == db.ComboWindowModeMax && maxWindow > 0 {
		return maxWindow
	}
	return minWindow
}

// comboStrategyFor returns the stored strategy row for a combo, or the zero
// value when settings were not loaded or the combo has no row. The zero row's
// unset ContextWindowMode is "min", so callers get the default mode.
func comboStrategyFor(settings *db.SettingsData, comboName string) db.ComboStrategy {
	if settings == nil || comboName == "" {
		return db.ComboStrategy{}
	}
	return settings.ComboStrategies[comboName]
}

// comboSeatWindowRange walks one level of a combo's seat list and returns the
// narrowest and widest context window its seats span, plus the narrowest max
// output. The widest window is what "max" mode advertises; the narrowest is
// what the default mode promises.
//
// A seat that is itself a combo name contributes *its own effective window*,
// not just its leaves': upstream resolves the nested combo's mode before the
// parent folds it (route.js comboSeatLimits calls resolveComboContextWindow on
// each nested result). Folding raw leaves instead made a nested combo's "max"
// or "custom" choice invisible to its parent, so a parent in min mode
// advertised the nested combo's narrowest leaf even when the nested combo
// promised more.
//
// Cycles are cut: a name already on the walk contributes nothing, which bounds
// a self-referencing combo (upstream's `visiting` set).
func (h *ChatHandler) comboSeatWindowRange(index comboIndex, seats []string, visiting map[string]bool, settings *db.SettingsData, cm map[string]*ModelInfo) (minWindow, maxWindow, maxOutput int) {
	for _, seat := range seats {
		if !strings.Contains(seat, "/") {
			nested, ok := index[seat]
			if !ok || visiting[seat] {
				continue
			}
			visiting[seat] = true
			nestedMin, nestedMax, nestedOut := h.comboSeatWindowRange(index, nested, visiting, settings, cm)
			delete(visiting, seat)
			ncs := comboStrategyFor(settings, seat)
			effective := resolveComboContextWindow(ncs.ContextWindowMode, ncs.ContextWindow, nestedMin, nestedMax)
			minWindow, maxWindow, maxOutput = foldWindowRange(minWindow, maxWindow, maxOutput, effective, nestedOut)
			continue
		}
		if isNonLLMComboSeat(seat) {
			continue
		}
		caps := h.comboSeatCapabilities(seat, cm)
		minWindow, maxWindow, maxOutput = foldWindowRange(minWindow, maxWindow, maxOutput, caps.ContextWindow, caps.MaxOutput)
	}
	return minWindow, maxWindow, maxOutput
}

// foldWindowRange widens the observed window range with one candidate and
// narrows max output to the smallest positive value. Zero means "unknown", so
// it never becomes a bound and never suppresses a value another seat knows.
func foldWindowRange(minWindow, maxWindow, maxOutput, candidateWindow, candidateMax int) (int, int, int) {
	if candidateWindow > 0 {
		if minWindow == 0 || candidateWindow < minWindow {
			minWindow = candidateWindow
		}
		if candidateWindow > maxWindow {
			maxWindow = candidateWindow
		}
	}
	if candidateMax > 0 && (maxOutput == 0 || candidateMax < maxOutput) {
		maxOutput = candidateMax
	}
	return minWindow, maxWindow, maxOutput
}

// CombosModelBucket is the disabledModels bucket combo names are filed under.
// /v1/models publishes a combo as a bare model id rather than under a provider
// prefix, so it needs its own bucket instead of borrowing a provider's.
const CombosModelBucket = "combos"

// publishedLLMCombo reports whether /v1/models (the LLM list) publishes this
// combo. No kind, or an explicit "llm" kind, means an LLM combo;
// webSearch/webFetch combos only appear under /v1/models/web.
func publishedLLMCombo(combo *models.Combo) bool {
	if combo == nil || combo.Name == "" {
		return false
	}
	if combo.Kind == nil {
		return true
	}
	kind := strings.TrimSpace(*combo.Kind)
	return kind == "" || kind == "llm"
}

// appendCombos lists combo names with the union of their leaf capabilities,
// matching upstream aggregateComboCapabilities, plus the combo-wide token
// limits upstream comboSeatLimits derives.
func (h *ChatHandler) appendCombos(data []ModelInfoObject, seen map[string]bool, isDisabled func(provider, modelID string) bool) []ModelInfoObject {
	if h.Repo == nil {
		return data
	}
	// One settings read for the whole page: the per-combo window mode lives in
	// comboStrategies, and reading it per combo is an N+1 on the ledger.
	settings, _ := h.Repo.GetSettings()
	var connMap map[string]*ModelInfo
	if conns, err := h.Repo.GetProviderConnections("", false); err == nil {
		connMap = make(map[string]*ModelInfo, len(conns)*4)
		for _, conn := range conns {
			if conn == nil || conn.Provider == "" {
				continue
			}
			info := &ModelInfo{Provider: conn.Provider, ConnectionID: conn.ID}
			connMap[conn.ID] = info
			if conn.Name != nil && *conn.Name != "" {
				connMap[*conn.Name] = info
				normName := strings.ToLower(strings.ReplaceAll(*conn.Name, " ", "-"))
				connMap[normName] = info
				connMap[strings.ToLower(*conn.Name)] = info
			}
		}
	}
	combos, err := h.Repo.GetCombos()
	if err != nil {
		return data
	}
	index := loadComboIndex(combos)
	for _, combo := range combos {
		if !publishedLLMCombo(combo) || seen[combo.Name] {
			continue
		}
		// Combos are part of the published list, so they are switchable on the
		// Models page like any other row. The bucket is separate because the
		// id is bare and belongs to no provider prefix.
		if isDisabled != nil && isDisabled(CombosModelBucket, combo.Name) {
			continue
		}
		seen[combo.Name] = true

		entry := ModelInfoObject{
			ID:      combo.Name,
			Object:  "model",
			OwnedBy: "combo",
		}
		if caps, ok := h.aggregateComboCapabilities(combo, connMap); ok {
			entry.Capabilities = caps
		}
		// Upstream publishes the combo-wide limits at the top level too (any
		// seat can serve the request, so the window is the smallest one in the
		// tree). A combo with no LLM seat at all publishes neither key rather
		// than a guess.
		contextWindow, maxOutput := h.comboSeatLimits(index, combo.Name, settings, connMap)
		entry.ContextLength = optionalTokenLimit(contextWindow)
		entry.MaxCompletionTokens = optionalTokenLimit(maxOutput)

		// Pricing: inherit from first leaf model
		if combo.Models != "" {
			var leaves []string
			if err := json.Unmarshal([]byte(combo.Models), &leaves); err == nil && len(leaves) > 0 {
				normalizeWebComboSeats(combo.Kind, leaves)
				if flattened, err := h.flattenComboModels(context.TODO(), leaves); err == nil && len(flattened) > 0 {
					first := flattened[0]
					if info := h.resolveModelEntryGuarded(context.TODO(), first, nil, connMap); info != nil && info.Provider != "" && info.Model != "" {
						entry.Pricing = pricing.BuildOpenRouterPricing(info.Provider, info.Model)
					} else if slash := strings.Index(first, "/"); slash > 0 {
						entry.Pricing = pricing.BuildOpenRouterPricing(first[:slash], first[slash+1:])
					}
				}
			}
		}

		data = append(data, entry)
	}
	return data
}

// aggregateComboCapabilities folds the leaf capabilities with upstream's
// aggregateComboCapabilities rules (`some` for most booleans, `every` for
// tools, first-leaf thinking fields, narrowest contextWindow, widest
func (h *ChatHandler) aggregateComboCapabilities(combo *models.Combo, connMap ...map[string]*ModelInfo) (*providers.ComboCapabilities, bool) {
	if combo == nil || combo.Models == "" {
		return nil, false
	}
	var cm map[string]*ModelInfo
	if len(connMap) > 0 {
		cm = connMap[0]
	}
	var leaves []string
	if err := json.Unmarshal([]byte(combo.Models), &leaves); err != nil || len(leaves) == 0 {
		return nil, false
	}
	normalizeWebComboSeats(combo.Kind, leaves)
	flattened, flatErr := h.flattenComboModels(context.TODO(), leaves)
	if flatErr != nil {
		flattened = leaves
	}

	caps := make([]providers.CapabilitiesDetail, 0, len(flattened))
	for _, leaf := range flattened {
		// Upstream aggregateComboCapabilities takes the provider's per-model
		// capability block verbatim. A live catalog resolver may publish a
		// whole block instead (kiro does: {thinking, agentic}), and then the
		// static table is no longer what describes this model, so its limits
		// must not be folded in as if they were known.
		if live, ok := h.liveCapabilityLeaf(leaf, cm); ok {
			caps = append(caps, providers.CapabilitiesDetail{
				ThinkingCanDisable: true,
				Reasoning:          live.Capabilities.Thinking,
				ContextWindow:      live.ContextLength,
				MaxOutput:          live.MaxOutput,
			})
			continue
		}
		providerID, modelID := "", leaf
		if info := h.resolveModelEntryGuarded(context.TODO(), leaf, nil, cm); info != nil {
			providerID, modelID = info.Provider, info.Model
		}
		caps = append(caps, providers.GetCapabilitiesDetailForModel(providerID, modelID))
	}
	merged, ok := providers.AggregateComboCapabilities(caps)
	if !ok {
		return nil, false
	}
	return &merged, true
}

// liveCapabilityLeaf returns the live capability block describing a combo
// seat, when a live catalog resolver publishes one for it. The connection for
// the seat's provider is resolved first because the live catalogs are
// per-connection (kiro: whoami + model list, grok-cli: /models).
func (h *ChatHandler) liveCapabilityLeaf(seat string, connMap ...map[string]*ModelInfo) (LiveModel, bool) {
	if h.Repo == nil {
		return LiveModel{}, false
	}
	var cm map[string]*ModelInfo
	if len(connMap) > 0 {
		cm = connMap[0]
	}
	info := h.resolveModelEntryGuarded(context.TODO(), seat, nil, cm)
	if info == nil {
		return LiveModel{}, false
	}
	conns, err := h.Repo.GetProviderConnections(info.Provider, true)
	if err != nil || len(conns) == 0 {
		return LiveModel{}, false
	}
	conn := conns[0]
	var connData shared.ConnectionData
	if conn.Data != "" {
		_ = json.Unmarshal([]byte(conn.Data), &connData)
	}
	for _, live := range h.resolveLiveCatalog(context.Background(), conn, &connData, info.Provider) {
		if live.Capabilities != nil && live.ID == info.Model {
			return live, true
		}
	}
	return LiveModel{}, false
}
