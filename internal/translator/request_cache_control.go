package translator

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"strings"

	"9router/proxy/internal/providers"
)

// PreservesClaudeCacheControl reports whether a Claude→OpenAI conversion must
// carry the Claude cache_control breakpoints through to the request body. This
// covers OpenRouter models served by Anthropic (provider "openrouter" with a
// wire model under the "anthropic/" prefix) and the DashScope providers that
// declare PreserveCacheControl (alicode, alicode-intl, alitp-intl, qwencloud,
// alims-intl). Stripping the markers on those lanes costs the prompt cache.
func PreservesClaudeCacheControl(provider, wireModel string) bool {
	if providers.PreservesCacheControl(provider) {
		return true
	}
	return provider == "openrouter" && strings.HasPrefix(strings.ToLower(wireModel), "anthropic/")
}

// PreservesOpenRouterAnthropicCacheControl reports whether a Claude→OpenAI
// conversion must carry the Claude cache_control breakpoints through to the
// request body. OpenRouter forwards the whole OpenAI body to the provider named
// in the model id; a model under the "anthropic/" prefix is served by
// Anthropic's own API, which honours the breakpoints a Claude Code caller
// sent. Stripping them there cost every Anthropic-backed OpenRouter model its
// prompt cache (upstream OmniRoute #19755 parity).
func PreservesOpenRouterAnthropicCacheControl(provider, wireModel string) bool {
	return provider == "openrouter" && strings.HasPrefix(strings.ToLower(wireModel), "anthropic/")
}

// capOpenAICacheControlBlocks enforces Anthropic's hard limit of four
// cache_control breakpoints on a translated request, keeping the last markers
// the client sent. The markers live on the OpenAI content blocks the filter
// preserves; a request that carried more than four would otherwise be answered
// with a 400.
func capOpenAICacheControlBlocks(req *OpenAIRequest) {
	// Gather every marker in document order so "last" means what it does to
	// the client: tools first, then the messages in order.
	markers := make([]jsontext.Value, 0, 4)
	for i := range req.Tools {
		if len(req.Tools[i].CacheControl) > 0 {
			markers = append(markers, req.Tools[i].CacheControl)
		}
	}
	for i := range req.Messages {
		for _, block := range openAIMessageContentBlocks(&req.Messages[i]) {
			if len(block.CacheControl) > 0 {
				markers = append(markers, block.CacheControl)
			}
		}
	}
	if len(markers) <= cacheControlMarkerBudget {
		return
	}
	// The tail of markers is what survives; drop the leading excess.
	drop := len(markers) - cacheControlMarkerBudget
	seen := 0
	for i := range req.Tools {
		if len(req.Tools[i].CacheControl) == 0 {
			continue
		}
		if seen < drop {
			req.Tools[i].CacheControl = nil
		}
		seen++
	}
	for i := range req.Messages {
		blocks := openAIMessageContentBlocks(&req.Messages[i])
		for j := range blocks {
			if len(blocks[j].CacheControl) == 0 {
				continue
			}
			if seen < drop {
				blocks[j].CacheControl = nil
			}
			seen++
		}
	}
}

// openAIMessageContentBlocks returns the message's content as a block slice so
// the caller can edit the blocks in place. A message whose content is a plain
// string has no blocks.
func openAIMessageContentBlocks(msg *OpenAIMessage) []OpenAIContentBlock {
	blocks, _ := msg.Content.([]OpenAIContentBlock)
	return blocks
}

// cacheControlMarkerBudget is how many cache_control markers a Messages
// request may carry — the upstream API's hard limit.
const cacheControlMarkerBudget = 4

func countCacheControlBlocks(req map[string]any) int {
	n := 0
	if sys, ok := req["system"].([]any); ok {
		for _, b := range sys {
			if m, ok := b.(map[string]any); ok && m["cache_control"] != nil {
				n++
			}
		}
	}
	if tools, ok := req["tools"].([]any); ok {
		for _, t := range tools {
			if m, ok := t.(map[string]any); ok && m["cache_control"] != nil {
				n++
			}
		}
	}
	if msgs, ok := req["messages"].([]any); ok {
		for _, m := range msgs {
			if mRaw, ok := m.(map[string]any); ok {
				if content, ok := mRaw["content"].([]any); ok {
					for _, b := range content {
						if bm, ok := b.(map[string]any); ok && bm["cache_control"] != nil {
							n++
						}
					}
				}
			}
		}
	}
	return n
}

func capCacheControlBlocks(req map[string]any) {
	var headMarkers []map[string]any
	var restMarkers []map[string]any

	// Head marker 1: last system block
	if sys, ok := req["system"].([]any); ok && len(sys) > 0 {
		if lastSys, ok := sys[len(sys)-1].(map[string]any); ok && lastSys["cache_control"] != nil {
			headMarkers = append(headMarkers, lastSys)
		}
	}
	// Head marker 2: last cacheable tool
	if tools, ok := req["tools"].([]any); ok {
		lastToolIdx := LastCacheableToolIndex(tools)
		if lastToolIdx >= 0 && lastToolIdx < len(tools) {
			if lastTool, ok := tools[lastToolIdx].(map[string]any); ok && lastTool["cache_control"] != nil {
				headMarkers = append(headMarkers, lastTool)
			}
		}
	}

	// Collect non-head markers from system, tools, and messages
	if sys, ok := req["system"].([]any); ok {
		for i := 0; i < len(sys)-1; i++ {
			if m, ok := sys[i].(map[string]any); ok && m["cache_control"] != nil {
				restMarkers = append(restMarkers, m)
			}
		}
	}
	if tools, ok := req["tools"].([]any); ok {
		lastToolIdx := LastCacheableToolIndex(tools)
		for i, t := range tools {
			if i != lastToolIdx {
				if m, ok := t.(map[string]any); ok && m["cache_control"] != nil {
					restMarkers = append(restMarkers, m)
				}
			}
		}
	}
	if msgs, ok := req["messages"].([]any); ok {
		for _, m := range msgs {
			if mRaw, ok := m.(map[string]any); ok {
				if content, ok := mRaw["content"].([]any); ok {
					for _, b := range content {
						if bm, ok := b.(map[string]any); ok && bm["cache_control"] != nil {
							restMarkers = append(restMarkers, bm)
						}
					}
				}
			}
		}
	}

	keep := cacheControlMarkerBudget - len(headMarkers)
	if keep < 0 {
		keep = 0
	}
	// Keep the tail-most `keep` markers from restMarkers, delete earlier ones
	excess := len(restMarkers) - keep
	if excess > 0 {
		for i := range excess {
			delete(restMarkers[i], "cache_control")
		}
	}
}

// Claude prompt-cache TTL choices for the head anchors.
const (
	ClaudeCacheTTL5m = "5m"
	ClaudeCacheTTL1h = "1h"
)

// claudeCacheAnchor builds the head-anchor marker for one TTL. An unknown or
// empty TTL keeps the default 5-minute window.
func claudeCacheAnchor(ttl string) map[string]any {
	if ttl == ClaudeCacheTTL1h {
		return map[string]any{"type": "ephemeral", "ttl": ClaudeCacheTTL1h}
	}
	return map[string]any{"type": "ephemeral"}
}

// AnchorClaudeCache ensures prompt-caching breakpoint lands on the last non-deferred tool.
// Port of open-sse/translator/formats/claude.js#lastCacheableToolIndex / anchorClaudeCache (#3567).
// It is AnchorClaudeCacheWithTTL at the default 5-minute window.
func AnchorClaudeCache(body []byte) []byte { return AnchorClaudeCacheWithTTL(body, "") }

// AnchorClaudeCacheWithTTL ensures prompt-caching breakpoints land on system/tool head anchors,
// the tool loop's final tool results, and at most 4 cache_control markers are dispatched
// (parity with #3567 / #8a81085a / upstream #49c761cd).
// ttl picks the head-anchor window: ClaudeCacheTTL1h costs 2x per written token but
// survives an idle gap up to an hour; the empty string and ClaudeCacheTTL5m both use
// the default 5-minute ephemeral marker.
func AnchorClaudeCacheWithTTL(body []byte, ttl string) []byte {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return body
	}

	// 1. Normalize bare content objects in messages
	if msgs, ok := req["messages"].([]any); ok {
		for _, m := range msgs {
			if mRaw, ok := m.(map[string]any); ok {
				normalizeMessageContent(mRaw)
			}
		}
	}

	// 2. Strip cache_control from deferred tools, anchor last cacheable tool
	if toolsRaw, ok := req["tools"].([]any); ok && len(toolsRaw) > 0 {
		last := LastCacheableToolIndex(toolsRaw)
		for i, t := range toolsRaw {
			if m, ok := t.(map[string]any); ok {
				if v, exists := m["defer_loading"]; exists && v == true {
					delete(m, "cache_control")
				}
				if i == last {
					want := claudeCacheAnchor(ttl)
					if cur, ok := m["cache_control"].(map[string]any); !ok || cur["type"] != "ephemeral" || cur["ttl"] != want["ttl"] {
						m["cache_control"] = want
					}
				} else if _, had := m["cache_control"]; had {
					delete(m, "cache_control")
				}
			}
		}
	}

	// 3. Head anchor for system prompt
	if sys, ok := req["system"].([]any); ok && len(sys) > 0 {
		lastSys := len(sys) - 1
		for i, sb := range sys {
			if m, ok := sb.(map[string]any); ok {
				if i == lastSys {
					want := claudeCacheAnchor(ttl)
					if cur, ok := m["cache_control"].(map[string]any); !ok || cur["type"] != "ephemeral" || cur["ttl"] != want["ttl"] {
						m["cache_control"] = want
					}
				} else {
					delete(m, "cache_control")
				}
			}
		}
	}

	// 4. Budget guard: if already >= the marker budget, cap and return
	if countCacheControlBlocks(req) >= cacheControlMarkerBudget {
		capCacheControlBlocks(req)
		if out, err := json.Marshal(req, json.Deterministic(true)); err == nil {
			return out
		}
		return body
	}

	// 5. A tool loop's final tool results sit after the head anchors, so they
	//    get the remaining slot of the budget when one is free.
	markFinalToolResults(req, len(body))

	// 6. Ensure total cache_control blocks <= the marker budget.
	capCacheControlBlocks(req)

	out, err := json.Marshal(req, json.Deterministic(true))
	if err != nil {
		return body
	}
	return out
}
