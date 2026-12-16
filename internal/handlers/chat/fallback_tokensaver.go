package chat

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"strings"

	"9router/proxy/internal/headroom"
	"9router/proxy/internal/log"
	"9router/proxy/internal/tokensaver"
	"9router/proxy/internal/translator"
)

// snapshot the chat handler refreshes after every dashboard save.
func (h *ChatHandler) claudeCacheTTL() string {
	if h.TokenSaver == nil {
		return translator.ClaudeCacheTTL5m
	}
	return h.TokenSaver.ClaudeCacheTTL()
}

func (h *ChatHandler) applyTokenSavers(ctx context.Context, body []byte, claudeNative bool, provider, model, keyID string) ([]byte, int, int, int, string) {
	// X-9Router-Token-Saver: off|0|false|bypass opts the whole request out of
	// every token saver — RTK, Caveman, Ponytail, ADHD, Headroom, system prompt
	// prefix/suffix — and the body is forwarded untouched with 0 tokens saved.
	if TokenSaverBypassEnabled(ctx) {
		return body, 0, 0, 0, ""
	}
	if h.TokenSaver == nil {
		return body, 0, 0, 0, ""
	}
	// Prompt-injection guard: tag (never block) flagged user content. Early
	// detection here means operators can see abuse before it reaches upstream.
	// Toggle via settings.injectionGuardEnabled (off bypasses the scan).
	if h.TokenSaver.InjectionGuardEnabled() {
		if inj := tokensaver.DetectInjection(body); inj.Flagged {
			log.Warn("guard", "prompt injection flagged", "reasons", inj.Reasons, "messageId", inj.MessageID)
		}
	}
	out := body
	var origTokens, savedTokens, savedPct int
	var rtkCategoryCounts string
	if h.TokenSaver.ReaAllowEnabled() {
		format := detectReaFormat(out, claudeNative)
		if next, did := tokensaver.ApplyReaAllow(out, format); did {
			out = next
		}
	}
	if h.TokenSaver.RTKEnabled() {
		rtkCfg := h.TokenSaver.RTKConfig()
		var rtkStats tokensaver.RTKCategoryCounts
		if next, did := tokensaver.CompressMessagesWithConfig(out, rtkCfg, &rtkStats); did {
			if len(rtkStats) > 0 {
				if raw, err := json.Marshal(rtkStats); err == nil {
					rtkCategoryCounts = string(raw)
				}
			}
			origTokens = len(out) / 4
			compressedTokens := len(next) / 4
			savedTokens = origTokens - compressedTokens
			savedPct = 0
			if origTokens > 0 {
				savedPct = (savedTokens * 100) / origTokens
			}
			log.Info(
				"token_saver", "RTK compressed tool output",
				"orig_est", origTokens,
				"compressed_est", compressedTokens,
				"saved_est", savedTokens,
				"saved_pct", fmt.Sprintf("%d%%", savedPct),
			)
			out = next
		}
	}
	if h.TokenSaver.DedupEnabled() {
		if next, did := tokensaver.DedupToolOutputs(out); did {
			nextOrig := len(out) / 4
			nextCompressed := len(next) / 4
			nextSaved := nextOrig - nextCompressed
			if nextSaved > 0 {
				// Dedup runs after RTK, so its saving stacks on the one
				// already measured — cumulative, matching what the provider
				// is about to be billed for (the headroom block below does
				// the same).
				if nextOrig > origTokens {
					origTokens = nextOrig
				}
				savedTokens += nextSaved
				if origTokens > 0 {
					savedPct = (savedTokens * 100) / origTokens
				}
				log.Info(
					"token_saver", "dedup folded repeated tool output",
					"orig_est", nextOrig,
					"compressed_est", nextCompressed,
					"saved_est", nextSaved,
					"total_saved_est", savedTokens,
					"saved_pct", fmt.Sprintf("%d%%", savedPct),
				)
			}
			out = next
		}
	}
	if cavemanEnabled, _ := h.TokenSaver.CavemanScoped(keyID, model); cavemanEnabled {
		if next, did := tokensaver.CompressInputMessages(out, h.TokenSaver.CavemanPreserveKeywords()); did {
			out = next
		}
	}
	// Context compaction ages the conversation: once the request outgrows the
	// serving model's budget, tool outputs behind the protected head and tail
	// fold into head/tail stubs. It runs after RTK and dedup, so what it
	// stubs is the already-folded output, and before the persona prompts,
	// which only append. An unknown window resolves to no budget and the pass
	// is a no-op, so a model the catalogue does not size is never compacted.
	if h.TokenSaver.CompactEnabled() {
		window, _ := modelContextLimits(provider, model)
		if next, res := tokensaver.CompactContextByBudget(out, tokensaver.CompactContextOptions{ModelContextWindow: window}); res.Compacted {
			nextOrig := res.EstimatedBefore
			nextSaved := nextOrig - res.EstimatedAfter
			if nextSaved > 0 {
				// Same cumulative accounting as RTK, dedup and headroom:
				// the totals describe the body the provider is about to be
				// billed for, not one stage's slice of it.
				if nextOrig > origTokens {
					origTokens = nextOrig
				}
				savedTokens += nextSaved
				if origTokens > 0 {
					savedPct = (savedTokens * 100) / origTokens
				}
				log.Info(
					"token_saver", "compact aged old tool output",
					"context_window", window,
					"est_before", nextOrig,
					"est_after", res.EstimatedAfter,
					"outputs_stubbed", res.CompactedOutputs,
					"saved_est", nextSaved,
					"total_saved_est", savedTokens,
					"saved_pct", fmt.Sprintf("%d%%", savedPct),
				)
			}
			out = next
		}
	}
	// Safe deterministic cleanup folds whitespace and drops duplicate system
	// prompts: the two lossless techniques of OmniRoute's lite mode. It runs
	// after the content savers (so it polishes what they left) and before the
	// persona prompts (which only append, and must not be folded into a
	// message they did not write). Fenced code passes byte-identical, so a
	// provider prompt cache still hits on the folded bytes.
	if h.TokenSaver.SafeCleanupEnabled() {
		if next, did := tokensaver.ApplySafeCleanup(out); did {
			nextOrig := len(out) / 4
			nextCompressed := len(next) / 4
			nextSaved := nextOrig - nextCompressed
			if nextSaved > 0 {
				// Same cumulative accounting as the savers above: the totals
				// describe the body the provider is about to be billed for.
				if nextOrig > origTokens {
					origTokens = nextOrig
				}
				savedTokens += nextSaved
				if origTokens > 0 {
					savedPct = (savedTokens * 100) / origTokens
				}
				log.Info(
					"token_saver", "safe cleanup folded whitespace and duplicate system prompts",
					"orig_est", nextOrig,
					"compressed_est", nextCompressed,
					"saved_est", nextSaved,
					"total_saved_est", savedTokens,
					"saved_pct", fmt.Sprintf("%d%%", savedPct),
				)
			}
			out = next
		}
	}
	inject := tokensaver.InjectSystemPrompt
	if claudeNative {
		inject = tokensaver.InjectSystemPromptClaude
	}
	// Persona prompts only ever add to the body, so the size before them is the
	// baseline each injection is measured against. The baseline moves after
	// every successful injection: a persona added on top of an earlier one adds
	// only its own prompt, and measuring it against the pre-persona length would
	// count the earlier persona's bytes a second time.
	beforeLen := len(out)
	cavemanEnabled, cavemanLevel := h.TokenSaver.CavemanScoped(keyID, model)
	if cavemanEnabled {
		bypass := false
		if h.TokenSaver.CavemanAutoClarity() && tokensaver.ShouldBypassCaveman(out) {
			bypass = true
		}
		if !bypass {
			prompt := tokensaver.GetCavemanPromptWithLang(cavemanLevel, h.TokenSaver.CavemanLanguage())
			if next, did := inject(out, prompt); did {
				out = next
				recordPersonaInjection(&origTokens, &savedTokens, beforeLen, len(next))
				beforeLen = len(out)
			}
		}
	}
	if h.TokenSaver.PonytailEnabled() {
		prompt := tokensaver.GetPonytailPrompt(h.TokenSaver.PonytailLevel())
		if next, did := inject(out, prompt); did {
			out = next
			recordPersonaInjection(&origTokens, &savedTokens, beforeLen, len(next))
			beforeLen = len(out)
		}
	}
	if h.TokenSaver.ADHDEnabled() {
		prompt := tokensaver.GetADHDPrompt(h.TokenSaver.ADHDLevel())
		if next, did := inject(out, prompt); did {
			out = next
			recordPersonaInjection(&origTokens, &savedTokens, beforeLen, len(next))
			// No baseline update: this is the last persona, so nothing reads
			// beforeLen again. A persona added after this one must move the
			// baseline here too, or it will count the prompts above it twice.
		}
	}
	// Headroom runs after the in-process savers and before the global prompt, so
	// it never sees the prompt this process is about to add.
	//
	// The client is built per call rather than cached on the handler: the engine
	// and the proxy URL are operator settings that can change while requests are
	// in flight, and a shared client would need a lock around every field read
	// to stay correct. Compress itself fails open on every refusal, so the only
	// cost of not caching is one struct allocation.
	//
	// The token counts are measured here rather than taken from the engine: the
	// same estimator RTK uses above, so a saving from either stage is comparable
	// on one scale and the usage page shows one number instead of two. Without
	// this, headroom-only compression left SavedTokens at 0, and the usage page
	// reported no compression at all on a request that was demonstrably
	// compressed — the analytics row is only written when SavedTokens > 0.
	if h.TokenSaver.HeadroomEnabled() {
		url, timeoutMs := h.TokenSaver.HeadroomEndpoint()
		engine := h.TokenSaver.HeadroomEngineName()
		// The built-in engine needs no URL, so a compression that is switched on
		// must not silently do nothing because the URL field happens to be empty.
		if url != "" || headroom.NormalizeEngine(engine) == headroom.EngineBuiltin {
			client := headroom.NewClientWithEngine(url, "", nil, engine)
			if next, did, err := client.Compress(ctx, out, "", timeoutMs); err == nil && did {
				nextOrig := len(out) / 4
				nextCompressed := len(next) / 4
				nextSaved := nextOrig - nextCompressed
				if nextSaved > 0 {
					// Headroom runs after RTK, so its saving is on top of the one
					// already measured: the totals are cumulative, matching what
					// the provider is about to be billed for.
					if nextOrig > origTokens {
						origTokens = nextOrig
					}
					savedTokens += nextSaved
					if origTokens > 0 {
						savedPct = (savedTokens * 100) / origTokens
					}
					log.Info(
						"token_saver", "headroom compressed request",
						"engine", headroom.NormalizeEngine(engine),
						"orig_est", nextOrig,
						"compressed_est", nextCompressed,
						"saved_est", nextSaved,
						"total_saved_est", savedTokens,
						"saved_pct", fmt.Sprintf("%d%%", savedPct),
					)
				}
				out = next
			}
		}
	}
	// Global system prompt, last in the chain so the prefix stays the first
	// thing the model reads and the suffix its last word — after every style
	// prompt has been appended in between. Skipped when a combo's own custom
	// prompt was already injected (the combo prompt replaces the global one).
	if h.TokenSaver.SystemPromptEnabled() && !ComboCustomPromptInjected(ctx) {
		// The active preset's example turns lead the conversation, ahead of
		// the original messages and of the system prompt.
		if pairs := h.TokenSaver.ActiveSystemPromptPairs(); len(pairs) > 0 {
			if next, did := tokensaver.InjectPromptPairs(out, pairs, claudeNative); did {
				out = next
			}
		}
		if prefix := h.TokenSaver.SystemPromptPrefix(); prefix != "" {
			if next, did := tokensaver.InjectPrefixSystemPrompt(out, prefix, claudeNative); did {
				out = next
			}
		}
		if suffix := h.TokenSaver.SystemPromptSuffix(); suffix != "" {
			if next, did := tokensaver.InjectSuffixSystemPrompt(out, suffix, claudeNative); did {
				out = next
			}
		}
	}
	return out, origTokens, savedTokens, savedPct, rtkCategoryCounts
}

// tokenSaverBypassKey carries the X-9Router-Token-Saver opt-out on the context.
type tokenSaverBypassKey struct{}

// WithTokenSaverBypass marks ctx as a token-saver bypass: no compression or
// prompt injection may run on this request.
func WithTokenSaverBypass(ctx context.Context) context.Context {
	return context.WithValue(ctx, tokenSaverBypassKey{}, true)
}

// TokenSaverBypassEnabled reports whether the request opted out of token saving.
func TokenSaverBypassEnabled(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, ok := ctx.Value(tokenSaverBypassKey{}).(bool)
	return ok && v
}

// comboCustomPromptKey carries the fact that a combo's own custom system prompt
// was already injected into the body, so the global system prompt prefix/suffix
// must not be added on top of it.
type comboCustomPromptKey struct{}

// WithComboCustomPrompt marks ctx as having received the combo's custom system
// prompt, so applyTokenSavers skips the global system prompt injection.
func WithComboCustomPrompt(ctx context.Context) context.Context {
	return context.WithValue(ctx, comboCustomPromptKey{}, true)
}

// ComboCustomPromptInjected reports whether a combo custom prompt was already
// injected into the request body.
func ComboCustomPromptInjected(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, ok := ctx.Value(comboCustomPromptKey{}).(bool)
	return ok && v
}

// isTokenSaverBypassValue reports whether an X-9Router-Token-Saver header value
// opts the request out of every token saver (false, 0, off, bypass,
// case-insensitive).
func isTokenSaverBypassValue(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "false", "0", "off", "bypass":
		return true
	default:
		return false
	}
}
