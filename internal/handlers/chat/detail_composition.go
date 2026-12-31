package chat

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
)

const (
	// Keep the largest twelve tool buckets and fold the rest into <other>.
	compositionToolCap = 12
	otherToolLabel     = "<other>"
	unknownToolLabel   = "<unknown>"
)

// requestComposition describes roles and tools without storing message text or
// raw client tool names. Every client tool name used as a label is hashed to
// tool:<hex>. Sizes use the forwarded JSON bytes, not the original wire bytes.
// Returns nil for bodies without a messages array.
func requestComposition(body []byte) map[string]any {
	var req struct {
		Messages []map[string]json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil || req.Messages == nil {
		return nil
	}

	names := compositionToolLabels(req.Messages)
	roleBytes := map[string]int{}
	toolBytes := map[string]int{}
	for _, m := range req.Messages {
		role := compositionRole(m["role"])
		countCompositionMessage(roleBytes, toolBytes, names, role, m)
	}

	return map[string]any{
		"messages":  len(req.Messages),
		"bytes":     roleBytes,
		"toolBytes": capToolBytes(toolBytes),
	}
}

func compositionRole(raw json.RawMessage) string {
	var role string
	_ = json.Unmarshal(raw, &role)
	switch role {
	case "developer":
		return "system"
	case "system", "user", "assistant", "tool":
		return role
	default:
		return "other"
	}
}

// compositionToolLabels indexes OpenAI calls.
// Resolve each nonempty call ID to its first label, even if the ID is reused.
func compositionToolLabels(messages []map[string]json.RawMessage) map[string]string {
	names := map[string]string{}
	labels := map[string]string{}
	remember := func(id, name string) {
		if _, exists := names[id]; id == "" || exists {
			return
		}
		label, exists := labels[name]
		if !exists {
			label = compositionToolLabel(name)
			labels[name] = label
		}
		names[id] = label
	}
	for _, m := range messages {
		if raw := m["tool_calls"]; len(raw) > 0 {
			var calls []struct {
				ID       string `json:"id"`
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			}
			if json.Unmarshal(raw, &calls) == nil {
				for _, c := range calls {
					remember(c.ID, c.Function.Name)
				}
			}
		}
	}
	return names
}

// Client-supplied names can carry PII or secrets, even when grammar-valid.
// The label namespace is disjoint from the synthetic buckets.
func compositionToolLabel(name string) string {
	sum := sha256.Sum256([]byte(name))
	var label [17]byte
	copy(label[:], "tool:")
	hex.Encode(label[5:], sum[:6])
	return string(label[:])
}

func countCompositionMessage(roles, tools map[string]int, names map[string]string, role string, m map[string]json.RawMessage) {
	raw := m["content"]
	switch role {
	case "tool":
		var id string
		_ = json.Unmarshal(m["tool_call_id"], &id)
		addCompositionToolBytes(roles, tools, names, id, len(raw))
	default:
		roles[role] += len(raw)
	}
}

func addCompositionToolBytes(roles, tools map[string]int, names map[string]string, id string, size int) {
	label, ok := names[id]
	if !ok {
		label = unknownToolLabel
	}
	roles["tool"] += size
	tools[label] += size
}

// capToolBytes keeps the largest compositionToolCap tools and sums the rest.
func capToolBytes(m map[string]int) map[string]int {
	type kv struct {
		name string
		n    int
	}
	if len(m) <= compositionToolCap {
		return m
	}
	// Rank only the retained buckets. Exact per-label totals still require m.
	var top [compositionToolCap]kv
	used, total := 0, 0
	for name, n := range m {
		total += n
		i := sort.Search(used, func(i int) bool {
			return n > top[i].n || n == top[i].n && name < top[i].name
		})
		if i == len(top) {
			continue
		}
		used = min(used+1, len(top))
		copy(top[i+1:used], top[i:used-1])
		top[i] = kv{name, n}
	}
	out := make(map[string]int, compositionToolCap+1)
	for _, e := range top {
		out[e.name] = e.n
		total -= e.n
	}
	out[otherToolLabel] = total
	return out
}
