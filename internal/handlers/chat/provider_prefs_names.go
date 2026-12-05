package chat

import (
	"sort"
	"strings"

	"github.com/samber/lo"
)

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

// splitProviderModel splits a "provider/model" entry into its two parts.
// An entry without a slash returns it whole as the provider, which is the
// shape resolveModelEntry itself produces for a bare provider.
func splitProviderModel(entry string) (provider, model string) {
	if i := strings.Index(entry, "/"); i >= 0 {
		return entry[:i], entry[i+1:]
	}
	return entry, ""
}
