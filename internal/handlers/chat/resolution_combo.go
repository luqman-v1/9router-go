package chat

import (
	"context"

	"9router/proxy/internal/providers"
	json "encoding/json/v2"
	"fmt"
	"strings"
)

// normalizeWebComboSeats auto-appends /search or /fetch for bare provider names
// in webSearch and webFetch combos, preserving compatibility with legacy combo definitions.
func normalizeWebComboSeats(kind *string, seats []string) {
	if kind == nil {
		return
	}
	suffix := ""
	switch *kind {
	case "webSearch":
		suffix = "/search"
	case "webFetch":
		suffix = "/fetch"
	default:
		return
	}
	for i, seat := range seats {
		if !strings.Contains(seat, "/") {
			seats[i] = seat + suffix
		}
	}
}

// expandComboModels recursively expands combo names into concrete model leaves
// with cycle detection (visiting map) and max depth guard (max 5).
func (h *ChatHandler) expandComboModels(ctx context.Context, models []string, visiting map[string]bool, depth int) []string {
	if depth > 5 {
		return nil
	}
	var out []string
	for _, m := range models {
		if !strings.Contains(m, "/") {
			if h.Repo == nil || visiting[m] {
				continue
			}
			if combo, err := h.Repo.GetComboByNameForRequest(ctx, m); err == nil && combo != nil && combo.Models != "" {
				subModels := combo.ModelNames()
				if len(subModels) == 0 {
					_ = json.Unmarshal([]byte(combo.Models), &subModels)
				}
				if len(subModels) > 0 {
					normalizeWebComboSeats(combo.Kind, subModels)
					if visiting == nil {
						visiting = make(map[string]bool, 4)
					}
					visiting[m] = true
					expanded := h.expandComboModels(ctx, subModels, visiting, depth+1)
					delete(visiting, m)
					out = append(out, expanded...)
					continue
				}
			}
			if aliasTarget, err := h.Repo.GetModelAlias(m); err == nil && aliasTarget != "" && strings.Contains(aliasTarget, "/") {
				m = aliasTarget
			} else {
				continue
			}
		}
		if len(out) == 0 || out[len(out)-1] != m {
			out = append(out, m)
		}
	}
	return out
}

// flattenComboModels recursively expands combo-name entries into concrete
// "provider/model" leaves, keeping order and deduping consecutive identical
// leaves so a nested combo can't create pointless rotation slots. Guards
// against cyclic combo references by skipping recursive cycles. Inner-combo
// strategies are not applied here; the top-level combo's strategy governs
// the flattened list.
func (h *ChatHandler) flattenComboModels(ctx context.Context, models []string) ([]string, error) {
	seen := make(map[string]bool)
	expanded := h.expandComboModels(ctx, models, seen, 0)
	if len(expanded) == 0 {
		return nil, fmt.Errorf("combo has no valid leaf models")
	}
	return expanded, nil
}

// stripModelContextMarker strips trailing [1m] marker that Claude Code appends for 1M context beta.
// Port of decolua/9router PR #3691 (open-sse/utils/modelMarkers.js).
// Claude Code sends model: "claude-opus-5[1m]" — the marker is client-side annotation, not a real model.
// It must be stripped before combo/alias/provider lookup, while anthropic-beta header still carries the capability.
func stripModelContextMarker(modelStr string) string {
	trimmed := strings.TrimSpace(modelStr)
	if len(trimmed) < 4 {
		return modelStr
	}
	// Case-insensitive check for trailing "[1m]"
	suffix := trimmed[len(trimmed)-4:]
	if strings.EqualFold(suffix, "[1m]") {
		// Only strip if it's a trailing marker, not bracket inside name
		return strings.TrimSpace(trimmed[:len(trimmed)-4])
	}
	return modelStr
}

// codexOnlyModelSlug reports whether a bare model id is served only by the
// Codex backend (open-sse/services/model.js MODEL_PREFIX_PROVIDERS). These
// slugs exist on backend-api/codex/models but not on the OpenAI API, so a bare
// id from the Codex CLI's picker used to fall through to the generic gpt-*
// rule and 404 for anyone holding only a Codex OAuth account (#4405).
//
// The rules are checked in upstream's order and ahead of the generic fallback;
// plain gpt-4*, gpt-3.5* and gpt-4o* deliberately do not match.
func codexOnlyModelSlug(model string) bool {
	lower := strings.ToLower(strings.TrimSpace(model))
	if lower == "" {
		return false
	}
	// codex-auto-review is the Codex CLI's virtual model. It carries no gpt
	// prefix, but it belongs to codex for the same reason (#4135).
	if lower == providers.CodexAutoReviewModel {
		return true
	}
	// gpt-5.<x> and gpt-6.<x>.
	if len(lower) > 7 && (strings.HasPrefix(lower, "gpt-5.") || strings.HasPrefix(lower, "gpt-6.")) {
		return true
	}
	// gpt-6-<variant>.
	if strings.HasPrefix(lower, "gpt-6-") {
		return true
	}
	return strings.HasPrefix(lower, "gpt-daybreak-") || strings.HasPrefix(lower, "gpt-reserve")
}
