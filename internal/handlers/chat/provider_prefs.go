package chat

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"encoding/json/jsontext"
	json "encoding/json/v2"

	"github.com/samber/lo"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/pricing"
)

// providerPreferences is the request-level provider routing object, the
// contract OpenRouter's API made standard: a client steers which providers
// may serve this turn without the operator changing any combo. The zero
// value is inert — a body without the object, or one that fails to decode,
// leaves every resolution path exactly as it was, so a client that does not
// send one pays nothing for the feature existing.
type providerPreferences struct {
	// Order tries these providers first, in this sequence. Entries outside
	// the list keep their relative order behind the listed ones.
	Order []string `json:"order"`
	// Only restricts candidates to these providers.
	Only []string `json:"only"`
	// Ignore excludes these providers.
	Ignore []string `json:"ignore"`
	// AllowFallbacks, when explicitly false, turns Order into a hard
	// allowlist: nothing outside it may serve the request. Left nil it
	// defaults to true, which keeps Order a preference rather than a
	// restriction.
	AllowFallbacks *bool `json:"allow_fallbacks"`
	// MaxPrice caps what a candidate may cost, in USD per million tokens,
	// on each axis independently. It is a client-side budget guard, not a
	// ranking: a candidate over the ceiling is removed from the set exactly
	// as Ignore removes one, and a request whose every candidate is over
	// the ceiling fails rather than routes to a provider the client
	// declared too expensive.
	MaxPrice *maxPriceCeiling `json:"max_price"`
	// Sort ranks the candidates Order left unpinned by one measured
	// metric: "price" (cheapest blended rate first), "latency" (lowest
	// mean request latency first) or "throughput" (highest measured
	// tokens/second first). It is a ranking, never a filter: nothing is
	// removed, and a candidate with no measurement for the metric ranks
	// after every measured one. A value the gateway does not know is
	// dropped at parse, so a typo leaves the request exactly where the
	// operator's strategy put it.
	Sort string `json:"sort,omitempty"`
	// RequireParameters, when true, drops every candidate whose declared
	// capabilities do not cover the parameters this request actually
	// carries — the tools it sent, the modalities in its trailing turn.
	// Without it a candidate can be dispatched a parameter it does not
	// support, which surfaces upstream as a 400 or as a silently dropped
	// field. Left false, every candidate is eligible exactly as before.
	RequireParameters bool `json:"require_parameters,omitempty"`
	// Requirements is the capability set read off this request's body,
	// carried here so the filter and both cache keys see one requirement.
	// It is omitempty so a steer without the filter renders the cache key it
	// always did.
	Requirements requirementSet `json:"requirements,omitempty"`
}

// requirementSet is the capability map a steered request resolved to. It
// carries a deterministic MarshalJSON: encoding/json/v2 does not sort map
// keys and canonical() feeds both cache keys, so a literal struct marshal
// gave two byte-identical requests two keys whenever more than one
// capability was detected — an identical request then missed the caches and
// could be answered twice by different providers.
type requirementSet map[string]bool

// MarshalJSON renders the set as the sorted capability list. An array, not
// a re-marshaled object: the list is the only order the encoder cannot
// invent, and every consumer already reduces the set to that same list
// through requiredCapabilityKeys.
func (r requirementSet) MarshalJSON() ([]byte, error) {
	return json.Marshal(requiredCapabilityKeys(r))
}

// maxPriceCeiling is OpenRouter's provider.max_price shape: a hard price
// ceiling expressed per axis, in USD per million tokens.
//
// Both fields are pointers so that {"max_price":{}} — an object with no
// cap in it — is inert. A non-pointer float64 would read that as a zero
// ceiling, which excludes every priced candidate and 400s a request that
// asked for nothing.
type maxPriceCeiling struct {
	Prompt     *float64 `json:"prompt"`
	Completion *float64 `json:"completion"`
}

// armed reports whether the ceiling states a real cap. An absent, nil, or
// empty object arms nothing: the request's price filtering is skipped
// entirely and candidates are left as the other preferences left them.
func (c *maxPriceCeiling) armed() bool {
	return c != nil && (c.Prompt != nil || c.Completion != nil)
}

// permits reports whether one candidate's list price sits at or below the
// ceiling, on every axis the client capped.
//
// A candidate with no price row is refused rather than waved through:
// OpenRouter documents the same behaviour ("max_price ... will prevent your
// request from running if the price is not available"), and a ceiling that
// cannot be checked on a candidate is not a ceiling. Free models price at
// zero and pass.
func (c *maxPriceCeiling) permits(provider, model string) bool {
	rates, ok := pricing.GetPricingForModel(provider, model)
	if !ok {
		return false
	}
	if c.Prompt != nil && rates.InputPer1M > *c.Prompt {
		return false
	}
	if c.Completion != nil && rates.OutputPer1M > *c.Completion {
		return false
	}
	return true
}

// summary renders the ceiling for an error message, so the client sees the
// cap it set and the axis that was exceeded.
func (c *maxPriceCeiling) summary() string {
	var parts []string
	if c.Prompt != nil {
		parts = append(parts, fmt.Sprintf("prompt<=%g", *c.Prompt))
	}
	if c.Completion != nil {
		parts = append(parts, fmt.Sprintf("completion<=%g", *c.Completion))
	}
	return "max_price=" + strings.Join(parts, ",")
}

// providerPreferencesKey is the body field the object arrives under. It is
// a 9router-go client-side routing hint, not an upstream request field, so
// it is stripped from the body before forwarding.
const providerPreferencesKey = "provider"

// nodePrefixToIDMap inverts the stored node map (node id → display prefix)
// into the prefix → node id shape the preferences filter matches on. One
// query per request that carries preferences; a caller without custom
// nodes gets nil and the static alias path answers every lookup.
//
// A lookup error is returned, not swallowed: an empty map would silently
// drop the node namespace from matching, and a preference that excludes a
// node by its client-facing prefix would then fail open — the exact
// opposite of what the steer promised. Callers fail closed on it.
func (h *ChatHandler) nodePrefixToIDMap() (map[string]string, error) {
	if h.Repo == nil {
		return nil, nil
	}
	byID, err := h.Repo.GetProviderNodePrefixMap()
	if err != nil {
		return nil, fmt.Errorf("read provider node prefixes: %w", err)
	}
	if len(byID) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(byID))
	for id, prefix := range byID {
		prefix = strings.ToLower(strings.TrimSpace(prefix))
		if prefix != "" {
			out[prefix] = strings.ToLower(strings.TrimSpace(id))
		}
	}
	return out, nil
}

// enforcePrefs filters a candidate list — a combo's members, or a
// capacity-adapter-augmented list — against the request's preferences and
// writes the 400 when nothing survives. It returns the filtered list and
// whether the handler must return.
//
// The adapter path matters: the capacity pool can prepend a capable model
// from another provider, and an injected entry that the client excluded
// would otherwise reach the fallback loop untouched.
func (h *ChatHandler) enforcePrefs(w http.ResponseWriter, prefs providerPreferences, candidates []string) ([]string, bool) {
	if !prefs.active() || len(candidates) == 0 {
		return candidates, false
	}
	prefixToNode, err := h.nodePrefixToIDMap()
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest,
			"provider preferences cannot be enforced: "+err.Error())
		return nil, true
	}
	kept, ferr := prefs.filterCandidates(candidates, prefixToNode)
	if ferr != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, ferr.Error())
		return nil, true
	}
	return kept, false
}

// takeProviderPreferences reads the provider object off a request body and
// returns the body with that member removed, in one pass.
//
// An armed require_parameters also resolves the capability set the request
// body carries, here rather than at each lane's own detection call: the
// filter runs inside resolution and inside the combo fallback recursion,
// neither of which holds the body, and the requirement has to reach both
// cache keys as part of the steer. It is the only extra decode the feature
// costs, and it is paid only by a request that asked for the filter — a
// steer-less body still does no work beyond the presence scan it always did.
//
// The scan is token-level rather than a literal-byte precheck: a JSON key
// may be written with escapes ("prov\u0069der") and still be the provider
// member, and a byte precheck silently skips both the steer and the strip
// for those bodies. jsontext name tokens compare unescaped, so the escaped
// spelling is found. A body without the member is returned untouched — the
// scan allocates nothing beyond the tokens it reads.

// providerPreferencesWire is the decode shape for the provider object. It
// embeds providerPreferences so every steer field decodes exactly once,
// but shadows MaxPrice with the raw value: a malformed ceiling has to be
// droppable on its own, without arming a zero cap and without aborting the
// members decoded after it. The outer field wins over the embedded one —
// it sits one level shallower — so the ceiling bytes land here and the
// sibling fields land in the embedded struct, whichever order the client
// wrote them in. jsontext.Value is the repo's raw-value carrier for this
// (internal/db/aliases.go, internal/headroom/mcp.go).
type providerPreferencesWire struct {
	providerPreferences
	// MaxPrice holds the raw max_price value, decoded separately by
	// takeProviderPreferences: only a well-formed, armed ceiling is kept.
	MaxPrice jsontext.Value `json:"max_price"`
}

func takeProviderPreferences(body []byte) (providerPreferences, []byte) {
	raw, err := providerMemberValue(body)
	if err != nil || len(raw) == 0 {
		return providerPreferences{}, body
	}
	// A malformed object decodes to the inert default: routing preferences
	// are a hint, and a typo in one must not take a working request down.
	//
	// max_price is decoded on its own, after the rest: encoding/json
	// allocates a *float64 before failing on a malformed axis (a string,
	// an out-of-range number), which armed a zero ceiling, and the failure
	// aborted the members written after it, so a client's only/order/
	// ignore was silently lost. A ceiling that fails to decode, or that
	// decodes to no cap at all, is dropped — the remaining steer still
	// applies — and only an armed ceiling is kept.
	var wire providerPreferencesWire
	_ = json.Unmarshal(raw, &wire)
	prefs := wire.providerPreferences
	if len(wire.MaxPrice) > 0 {
		var ceiling maxPriceCeiling
		if err := json.Unmarshal(wire.MaxPrice, &ceiling); err == nil && ceiling.armed() {
			prefs.MaxPrice = &ceiling
		}
	}
	// normalizeSort arms only a metric the gateway can measure; anything
	// else is dropped so a misspelled field reads exactly like an absent
	// one, the same fail-open shape the ceiling above uses.
	prefs.Sort = normalizeSort(prefs.Sort)
	if prefs.RequireParameters {
		prefs.Requirements = DetectRequiredCapabilities(body)
	}
	return prefs, spliceWithoutProvider(body)
}

// parseProviderPreferences reads the provider object off a request body.
// Thin wrapper over takeProviderPreferences for callers that only need the
// steer; see there for why the precheck is token-level.
func parseProviderPreferences(body []byte) providerPreferences {
	prefs, _ := takeProviderPreferences(body)
	return prefs
}

// stripProviderPreferencesField removes the client-side provider object
// from a body that carries one, so the field never reaches an upstream
// provider, where a strict OpenAI-compatible endpoint would reject an
// unknown top-level field. Returns the original slice untouched when there
// is nothing to remove.
func stripProviderPreferencesField(body []byte) []byte {
	raw, err := providerMemberValue(body)
	if err != nil || len(raw) == 0 {
		// No top-level provider member: the body is returned untouched, so
		// a steer-less request is byte-identical before and after this call
		// — the exact-prompt cache keys on that identity.
		return body
	}
	return spliceWithoutProvider(body)
}

// spliceWithoutProvider removes the top-level provider member from a body
// already known to carry one. Presence was established by the caller's scan,
// so this is the only pass over the body on a steered request.
func spliceWithoutProvider(body []byte) []byte {
	dec := jsontext.NewDecoder(bytes.NewReader(body))
	tok, err := dec.ReadToken()
	if err != nil || tok.Kind() != '{' {
		return body
	}
	var out bytes.Buffer
	enc := jsontext.NewEncoder(&out)
	if err := enc.WriteToken(tok); err != nil {
		return body
	}
	for dec.PeekKind() != 0 {
		tok, err := dec.ReadToken()
		if err != nil {
			return body
		}
		if tok.Kind() == '}' {
			if err := enc.WriteToken(tok); err != nil {
				return body
			}
			break
		}
		// The provider member is dropped whole — name and value — and every
		// other member is copied with its value read as one raw value, so
		// nested content is never token-walked.
		name := tok.String()
		if name == providerPreferencesKey {
			if _, err := dec.ReadValue(); err != nil {
				return body
			}
			continue
		}
		if err := enc.WriteToken(tok); err != nil {
			return body
		}
		value, err := dec.ReadValue()
		if err != nil {
			return body
		}
		if err := enc.WriteValue(value); err != nil {
			return body
		}
	}
	// The encoder terminates a top-level value with a newline; the splice
	// must not add one byte the client did not send.
	return bytes.TrimSuffix(out.Bytes(), []byte("\n"))
}

// providerMemberValue scans a body's top-level members and returns the raw
// bytes of the provider member's value, or nil when the body has no such
// member. The scan writes nothing, so it is the cheap presence gate the
// splice and the parse both run before doing any work. Name tokens compare
// unescaped, which is what lets an escaped key spelling ("prov\u0069der")
// be recognised as the member.
func providerMemberValue(body []byte) (jsontext.Value, error) {
	// Fast path: a body with neither the literal key nor an escape sequence
	// cannot name the member. Every escaped spelling of "provider" contains
	// a \u escape ("prov\u0069der"), so this gate never has a false negative,
	// and the common steer-less body returns without a token walk.
	if !bytes.Contains(body, []byte(`"`+providerPreferencesKey+`"`)) && !bytes.Contains(body, []byte(`\u`)) {
		return nil, nil
	}
	dec := jsontext.NewDecoder(bytes.NewReader(body))
	tok, err := dec.ReadToken()
	if err != nil || tok.Kind() != '{' {
		return nil, nil
	}
	var raw jsontext.Value
	for dec.PeekKind() != 0 {
		tok, err := dec.ReadToken()
		if err != nil {
			return nil, err
		}
		if tok.Kind() == '}' {
			break
		}
		name := tok.String()
		value, err := dec.ReadValue()
		if err != nil {
			return nil, err
		}
		if name == providerPreferencesKey {
			// The decoder owns ReadValue's buffer and reuses it on the next
			// call, so the captured value must be copied out — an aliased
			// slice decodes as garbage once the loop continues.
			raw = append(jsontext.Value(nil), value...)
		}
	}
	return raw, nil
}

// canonical renders the preferences as deterministic bytes for the cache
// keys: a struct marshal, so the field order is fixed and two clients that
// spelled the same steer differently (key order, whitespace) share one key.
// An inert preference set renders to nil, and nil adds nothing to a key —
// a steer-less request keeps exactly its historical cache key.
func (p providerPreferences) canonical() []byte {
	if !p.active() {
		return nil
	}
	encoded, err := json.Marshal(p)
	if err != nil {
		return nil
	}
	return encoded
}

// active reports whether any preference was set, so a caller that did not
// ask for steering skips every later step.
//
// An armed filter counts as active on its own — the price ceiling and the
// parameter requirement both remove candidates and both move the request
// onto the steer's cache key, so a request that capped its spend or pinned
// its parameters cannot be served a response cached for one that did not.
func (p providerPreferences) active() bool {
	return len(p.Order) > 0 || len(p.Only) > 0 || len(p.Ignore) > 0 ||
		p.AllowFallbacks != nil || p.MaxPrice.armed() || p.RequireParameters ||
		p.Sort != ""
}

// filterCandidates applies the preferences to a resolved candidate list —
// a combo's flattened members, or a one-entry single-model list — and
// returns the survivors in decision order. The contract when nothing
// survives is an error, not a silent fall through to the unfiltered set:
// a caller that said "only these providers" must never be served by a
// provider it excluded.
func (p providerPreferences) filterCandidates(candidates []string, prefixToNode map[string]string) ([]string, error) {
	if !p.active() || len(candidates) == 0 {
		return candidates, nil
	}
	only := providerIDSet(p.Only)
	ignore := providerIDSet(p.Ignore)
	orderSet := providerIDSet(p.Order)
	order := providerIDList(p.Order)
	hardOrder := p.AllowFallbacks != nil && !*p.AllowFallbacks && len(order) > 0

	kept := lo.Filter(candidates, func(entry string, _ int) bool {
		if len(only) > 0 && !entryMatchesAny(only, entry, prefixToNode) {
			return false
		}
		if entryMatchesAny(ignore, entry, prefixToNode) {
			return false
		}
		return !hardOrder || entryMatchesAny(orderSet, entry, prefixToNode)
	})

	// The price ceiling runs over the survivors, after the membership rules,
	// so the error a client sees names the preference that emptied the set.
	kept = p.MaxPrice.filterCandidates(kept, prefixToNode)

	// The parameter requirement runs last, over what price and membership
	// left: a candidate that cannot serve a parameter the request carries is
	// not a candidate, for the same reason an excluded provider is not.
	kept = p.filterByRequirements(kept, prefixToNode)

	kept = orderCandidates(kept, order, prefixToNode)
	if len(kept) == 0 {
		return nil, fmt.Errorf("no provider left to route to: the request's provider preferences (%s) exclude every candidate", p.summary())
	}
	return kept, nil
}

// filterCandidates removes the candidates a ceiling refuses from a list the
// membership rules have already filtered. A nil or unarmed ceiling returns
// the slice untouched, so a request without a price cap walks the same code
// path it always did.
func (c *maxPriceCeiling) filterCandidates(candidates []string, prefixToNode map[string]string) []string {
	if !c.armed() || len(candidates) == 0 {
		return candidates
	}
	return lo.Filter(candidates, func(entry string, _ int) bool {
		_, model := splitProviderModel(entry)
		return c.permits(entryProviderID(entry, prefixToNode), model)
	})
}

// filterByRequirements removes the candidates that cannot serve every
// parameter the request carries. It reuses the satisfaction check the
// capacity adapter already runs, so one capability question is answered one
// way everywhere in the gateway.
//
// A request that detected nothing to require passes every candidate: with an
// empty requirement set the check is vacuous, and the steer then costs
// nothing but its cache-key bytes. A candidate the capability table cannot
// price a verdict for — a bare entry with no model part — does not satisfy,
// which is the same fail-closed shape the ceiling uses.
func (p providerPreferences) filterByRequirements(candidates []string, prefixToNode map[string]string) []string {
	if !p.RequireParameters || len(candidates) == 0 {
		return candidates
	}
	required := requiredCapabilityKeys(p.Requirements)
	if len(required) == 0 {
		return candidates
	}
	return lo.Filter(candidates, func(entry string, _ int) bool {
		return modelSatisfiesHard(entry, required)
	})
}

// requiredCapabilityKeys renders a requirement map as the sorted key slice
// the satisfaction check consumes. A nil or empty map yields no keys.
//
// Sorted, not map-ordered: the same set feeds the canonical cache key and
// the error message that names a model's missing parameter, and both have
// to read the same for the same request.
func requiredCapabilityKeys(required map[string]bool) []string {
	if len(required) == 0 {
		return nil
	}
	keys := make([]string, 0, len(required))
	for k, on := range required {
		if on {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

// allowsSingle reports the error a single-model request carries when its
// one resolved provider is excluded or over its price ceiling, and nil when
// it is permitted. Order alone never excludes a single-model request: there
// is nothing to reorder.
func (p providerPreferences) allowsSingle(providerID, model string, prefixToNode map[string]string) error {
	if !p.active() {
		return nil
	}
	id := normalizeProviderToken(providerID)
	if len(p.Only) > 0 && !spellingMatches(p.Only, id, prefixToNode) {
		return fmt.Errorf("provider %q is not in the request's provider preferences (only %s)", id, p.summary())
	}
	if spellingMatches(p.Ignore, id, prefixToNode) {
		return fmt.Errorf("provider %q is excluded by the request's provider preferences (%s)", id, p.summary())
	}
	if p.AllowFallbacks != nil && !*p.AllowFallbacks && len(p.Order) > 0 && !spellingMatches(p.Order, id, prefixToNode) {
		return fmt.Errorf("provider %q is outside the request's provider order with fallbacks disabled (%s)", id, p.summary())
	}
	// The ceiling is checked against the provider the request actually
	// resolved to, not the spelling the client wrote: a node id and its
	// registry prefix can price differently, and only the resolved one is
	// about to be charged.
	if p.MaxPrice.armed() && !p.MaxPrice.permits(id, model) {
		return fmt.Errorf("provider %q (model %q) is over the request's price ceiling (%s)",
			id, model, p.MaxPrice.summary())
	}
	// The parameter requirement is checked the same way, against the model
	// that is about to be dispatched a parameter it may not support.
	if keys := requiredCapabilityKeys(p.Requirements); len(keys) > 0 {
		if !modelSatisfiesHard(id+"/"+model, keys) {
			return fmt.Errorf("provider %q (model %q) does not support every parameter the request carries (%s)",
				id, model, strings.Join(keys, ","))
		}
	}
	return nil
}

// summary renders the active preferences for an error message, so the
// client sees which steer emptied the candidate set.
func (p providerPreferences) summary() string {
	var parts []string
	if len(p.Only) > 0 {
		parts = append(parts, "only="+strings.Join(p.Only, ","))
	}
	if len(p.Ignore) > 0 {
		parts = append(parts, "ignore="+strings.Join(p.Ignore, ","))
	}
	if len(p.Order) > 0 {
		parts = append(parts, "order="+strings.Join(p.Order, ","))
	}
	if p.AllowFallbacks != nil && !*p.AllowFallbacks {
		parts = append(parts, "allow_fallbacks=false")
	}
	if p.MaxPrice.armed() {
		parts = append(parts, p.MaxPrice.summary())
	}
	if p.RequireParameters {
		parts = append(parts, "require_parameters")
	}
	return strings.Join(parts, " ")
}

// normalizeProviderToken folds a provider spelling to its canonical id:
// trimmed, lowercased, and run through the alias table so "oa" and "openai"
// are one name. Unknown spellings pass through unchanged, which is what
// lets a custom provider-node id match itself.
func normalizeProviderToken(token string) string {
	return resolveProviderAlias(strings.ToLower(strings.TrimSpace(token)))
}

func providerIDSet(tokens []string) map[string]bool {
	set := make(map[string]bool, len(tokens)*2)
	for _, token := range tokens {
		raw := strings.ToLower(strings.TrimSpace(token))
		if raw != "" {
			set[raw] = true
		}
		// Alias resolution is additive, never replacing: a spelling that is
		// both a registry alias and a registered node prefix ("oa") must
		// match either reading, so a steer written that way can never
		// silently exclude less than the client asked for.
		if id := resolveProviderAlias(raw); id != "" {
			set[id] = true
		}
	}
	return set
}

func providerIDList(tokens []string) []string {
	var out []string
	for _, token := range tokens {
		raw := strings.ToLower(strings.TrimSpace(token))
		if raw == "" {
			continue
		}
		out = append(out, raw)
		if id := resolveProviderAlias(raw); id != "" && id != raw {
			out = append(out, id)
		}
	}
	return lo.Uniq(out)
}

// entryProviderID reports the provider id a "provider/model" entry
// dispatches through. prefixToNode maps a custom provider-node prefix to
// that node's id, which is the provider id node-prefixed entries resolve
// to; without a hit the prefix itself is the id (a canonical provider id
// or an alias of one).
func entryProviderID(entry string, prefixToNode map[string]string) string {
	prefix, _ := splitProviderModel(entry)
	prefix = strings.ToLower(strings.TrimSpace(prefix))
	if node, ok := prefixToNode[prefix]; ok && node != "" {
		return node
	}
	return normalizeProviderToken(prefix)
}

// entryMatchesAny reports whether a candidate entry is named by the token
// set, under either of its spellings: the provider id it dispatches to, or
// the literal prefix the client wrote. The prefix spelling is taken
// literally — a prefix that is also a registry alias ("oa" with an OpenAI
// node behind it) must not be alias-folded, because custom prefixes shadow
// aliases in resolution and folding it would exclude the custom node as if
// it were the registry provider.
func entryMatchesAny(set map[string]bool, entry string, prefixToNode map[string]string) bool {
	if len(set) == 0 {
		return false
	}
	if set[entryProviderID(entry, prefixToNode)] {
		return true
	}
	prefix, _ := splitProviderModel(entry)
	return set[strings.ToLower(strings.TrimSpace(prefix))]
}

// spellingMatches is entryMatchesAny for the single-model path, where the
// entry's spelling is the resolved provider id and any registered prefix of
// that node.
func spellingMatches(tokens []string, id string, prefixToNode map[string]string) bool {
	set := providerIDSet(tokens)
	if set[id] {
		return true
	}
	for prefix, node := range prefixToNode {
		if node == id && set[strings.ToLower(strings.TrimSpace(prefix))] {
			return true
		}
	}
	return false
}

// orderCandidates stably moves entries whose provider appears in order to
// the front, in the order's sequence; unlisted entries keep their relative
// order behind them. A stable sort matters: equal-rank entries must not be
// shuffled by Go's unstable sort.
func orderCandidates(entries, order []string, prefixToNode map[string]string) []string {
	if len(order) == 0 || len(entries) < 2 {
		return entries
	}
	rank := func(entry string) int {
		if i := lo.IndexOf(order, entryProviderID(entry, prefixToNode)); i >= 0 {
			return i
		}
		// The prefix spelling is matched literally, never alias-folded: a
		// prefix that is a registered custom node is not the registry
		// provider that shares its spelling, so folding it here would rank
		// the custom node as that provider.
		prefix, _ := splitProviderModel(entry)
		if i := lo.IndexOf(order, strings.ToLower(strings.TrimSpace(prefix))); i >= 0 {
			return i
		}
		return len(order)
	}
	out := make([]string, len(entries))
	copy(out, entries)
	sort.SliceStable(out, func(i, j int) bool { return rank(out[i]) < rank(out[j]) })
	return out
}

// providerPreferencesFromContext returns the request's preferences, set by
// withProviderPreferences. The combo fallback loop reads it so the client's
// order outranks the strategy's ranking.
func providerPreferencesFromContext(ctx context.Context) providerPreferences {
	if prefs, ok := ctx.Value(providerPrefsKey{}).(providerPreferences); ok {
		return prefs
	}
	return providerPreferences{}
}

type providerPrefsKey struct{}

func withProviderPreferences(ctx context.Context, prefs providerPreferences) context.Context {
	if !prefs.active() {
		return ctx
	}
	return context.WithValue(ctx, providerPrefsKey{}, prefs)
}

// reorder applies just the ordering half of the preferences to an already
// filtered candidate list. The combo fallback loop runs the operator's
// strategy (smart, tokenmaxxing, cascade, rotation) after resolution, and
// any of them can reorder again — the client's steer is the
// highest-priority rule, so it is reapplied last. A prefix-map failure
// degrades to the strategy's order: ordering is a preference, not a
// safety property, and the exclusion checks already ran fail-closed.
//
// metrics carries the sort measurements the caller pre-fetched (empty
// unless the request armed sort: "latency" or "throughput"); see
// provider_sort.go. Order is applied first, then sort ranks only the
// candidates Order left unpinned.
func (p providerPreferences) reorder(candidates []string, prefixToNode map[string]string, metrics sortMetrics) []string {
	if !p.active() || len(candidates) < 2 {
		return candidates
	}
	ordered := orderCandidates(candidates, providerIDList(p.Order), prefixToNode)
	if p.Sort == "" {
		return ordered
	}
	return sortTailByMetric(ordered, p.Order, prefixToNode, p.Sort, metrics)
}

// splitProviderModel splits a "provider/model" entry into its two parts.
// An entry without a slash returns it whole as the provider, which is the
// shape resolveModelEntry itself produces for a bare provider.
func splitProviderModel(entry string) (provider, model string) {
	if i := strings.Index(entry, "/"); i >= 0 {
		return entry[:i], entry[i+1:]
	}
	return entry, ""
}
