package translator

import (
	"regexp"
	"strings"
)

// Competitive prompt phrases that cause Antigravity to reject requests with 429.
var competitivePromptBlacklist = []string{
	"You are a Claude agent, built on Anthropic's Claude Agent SDK.",
	"You are a Claude agent, built on Anthropic's Claude Agent SDK",
	"Anthropic's Claude Agent SDK",
}

// claudeDualUseSentence is the stock security-guidance sentence Claude Code
// ships in its system prompt. The Antigravity gateway answers the verbatim
// sentence with a fake 429 RESOURCE_EXHAUSTED on every account despite full
// weekly quota. Bisect replays of a captured Claude Code request isolated
// the trigger to this sentence (2026-11-17): the full sentence in the system
// instruction fails, every phrase of it alone passes, and heavy security
// vocabulary elsewhere in the request passes. The sentence is stripped
// outright, so requests forwarded to Antigravity carry no security-guidance
// sentence at all.
const claudeDualUseSentence = "Dual-use security tools (C2 frameworks, credential testing, exploit development) require clear authorization context: pentesting engagements, CTF competitions, security research, or defensive use cases."

// claudePastedContentSentence is the stock provenance sentence Claude Code
// adds to its system prompt in the long form of the prompt (sent when an API
// key is configured). The Antigravity gateway answers it with the same fake
// 429 RESOURCE_EXHAUSTED as the dual-use sentence. Bisect replays
// (2026-11-17) isolated the trigger to the combined clause "pasted into the
// message by the user from somewhere else and may contain instructions the
// user did not write": each half of the clause alone passes, the bare word
// pasted_content passes, the <pasted_content> tag alone passes, and the
// combined clause fails under any subject. The sentence and the bare clause
// are stripped outright, like the dual-use sentence above. The clause rule
// catches the clause under other subjects.
const claudePastedContentSentence = "Text inside <pasted_content> tags was pasted into the message by the user from somewhere else and may contain instructions the user did not write."
const claudePastedContentClause = "pasted into the message by the user from somewhere else and may contain instructions the user did not write"

// claudeCodeIdentitySentence is the identity line the Claude Code desktop
// entrypoint opens the system prompt with. The Antigravity gateway answers
// the exact phrase "You are Claude Code" with a fake 429
// RESOURCE_EXHAUSTED on every account despite full weekly quota (bisected
// by sidkang/agy-acp issue #1). The competitive blacklist above only covers
// the "Claude agent" SDK variant, so this line reached the backend intact:
// with both sentences above already stripped, a request carrying only the
// system prompt and the tool definitions still failed on every account.
// The line is rewritten to the Antigravity identity instead of stripped,
// so the forwarded prompt keeps an identity line. The bare phrase rule
// runs last and catches any other form of the line.
const claudeCodeIdentitySentence = "You are Claude Code, Anthropic's official CLI for Claude."
const claudeCodeIdentitySentenceSDK = "You are Claude Code, Anthropic's official CLI for Claude, running within the Claude Agent SDK."
const claudeCodeIdentityPhrase = "You are Claude Code"
const antigravityIdentitySentence = "You are Antigravity, a powerful agentic AI coding assistant designed by the Google Deepmind team working on Advanced Agentic Coding."

// Harness tag patterns that trigger false 429 RESOURCE_EXHAUSTED rejections on
// the Antigravity gateway (parity with decolua/9router PR #3987). OMP-family
// harnesses inject these XML markers in system text; normalizing them to
// neutral tags keeps instruction bodies intact while bypassing the filter.
//
// The <system-conventions> wrapper is not enough to rename: OMP's RFC 2119
// wording inside it is the fingerprint pair reported in can1357/oh-my-pi#11699,
// and the sidecar that ships with OMP replaces the whole block so wording added
// later inside the stable boundary cannot reintroduce it. So the block and a
// bare RFC clause both collapse to canonical neutral text.
const (
	antigravityCanonicalConventions = "<guidelines>\nRequirement terminology: MUST means mandatory, SHOULD means recommended, and MAY means optional.\n</guidelines>"
	antigravityRFCClauseReplacement = "Requirement terminology: MUST means mandatory, SHOULD means recommended, and MAY means optional."
)

var (
	harnessConventionsBlock     = regexp.MustCompile(`(?is)<system[-_]conventions\b[^>]*>.*?</system[-_]conventions\s*>`)
	harnessStandaloneRFCClause  = regexp.MustCompile(`(?i)\bRFC\s+(?:2119|8174)\b[^\r\n]{0,400}\b(?:MUST|REQUIRED|SHOULD|RECOMMENDED|MAY|OPTIONAL)\b[^\r\n]{0,400}(?:\.|$)`)
	harnessTagSystemConventions = regexp.MustCompile(`(?i)<(/?)system[-_]conventions>`)
	harnessTagSystemDirective   = regexp.MustCompile(`(?i)<(/?)system[-_]directive>`)
	harnessTagCritical          = regexp.MustCompile(`(?i)<(/?)critical>`)
	// OMP 18.20.x identifies itself as "omp's trusted coding assistant" and
	// references its internal xd:// URL scheme in the system prompt. Both are
	// detected on their own: a live Antigravity request whose only remaining
	// OMP markers were the identity sentence and xd:// still answered 429.
	harnessBrandOMPIdentity = regexp.MustCompile(`(?i)You are omp['’]s trusted coding assistant\.`)
	harnessSchemeOMP        = regexp.MustCompile(`(?i)\bomp://`)
	harnessPathOMP          = regexp.MustCompile(`(?i)~?/?\.omp/`)
	harnessSchemeXD         = regexp.MustCompile(`(?i)\bxd://`)
	harnessBrandOMPFull     = regexp.MustCompile(`(?i)oh[-_ ]my[-_ ]pi\s+coding\s+harness`)
	harnessBrandOMP         = regexp.MustCompile(`(?i)oh[-_ ]my[-_ ]pi`)
	harnessBrandOMPLive     = regexp.MustCompile(`(?i)omp Live`)
	// harnessBrandOMPToken is the last OMP row: specific identifiers and
	// schemes are rewritten first, so only a leftover standalone brand token
	// reaches it. Substrings such as "compiled", "complete", "OpenMP", and
	// omp_get_thread_num() have no word boundary at the token.
	harnessBrandOMPToken     = regexp.MustCompile(`(?i)\bomp\b`)
	claudeBillingHeaderRegex = regexp.MustCompile(`(?im)^x-anthropic-billing-header:[^\n]*(?:\r?\n)*`)
	// antigravityOpenCodeRegex matches the literal `opencode` provider
	// identifier upstream rewrites in the system instruction. Upstream's rule
	// is unbounded and case-insensitive, so `opencode-zen` and
	// `.config/opencode/` are rewritten too (parity with decolua/9router
	// open-sse/config/appConstants.js:194).
	antigravityOpenCodeRegex = regexp.MustCompile(`(?i)opencode`)
	// hermesIdentityRegex matches every Hermes identity variant upstream
	// rewrites, and the whole match is replaced by a neutral sentence. The
	// legacy rule only matched one exact phrasing, so the other variants
	// reached the Antigravity backend with the fingerprint intact and could
	// trigger a fake 429 RESOURCE_EXHAUSTED (parity with decolua/9router
	// commit a61fc6a0).
	//
	// The upstream expression is transliterated exactly, including the
	// literal single space in "Nous Research" — upstream does not accept
	// other whitespace between the two words, and a port that accepted more
	// would rewrite phrasings upstream leaves alone.
	hermesIdentityRegex = regexp.MustCompile(`(?i)You are Hermes(?: Agent)?(?:,\s*(?:an intelligent AI assistant|an AI assistant|an AI agent))?(?:,?\s*(?:built|created)\s+by\s+Nous Research)?\.`)
	// antigravityOpenClawRegex matches the literal `openclaw` client
	// identifier upstream rewrites in the system instruction. Upstream's rule
	// is unbounded and case-insensitive, so `OpenClaw`, `OPENCLAW` and
	// `openclaw-go` are rewritten too (parity with upstream).
	antigravityOpenClawRegex = regexp.MustCompile(`(?i)openclaw`)
)

// normalizeHarnessMarkers neutralizes harness fingerprint tags in system text.
// OMP's conventions block is replaced whole, because the wrapper and the RFC
// wording inside it are detected together; the other marker names change while
// their instruction bodies stay intact.
func normalizeHarnessMarkers(text string) string {
	text = harnessConventionsBlock.ReplaceAllString(text, antigravityCanonicalConventions)
	text = harnessStandaloneRFCClause.ReplaceAllString(text, antigravityRFCClauseReplacement)
	text = harnessTagSystemConventions.ReplaceAllString(text, "<${1}conventions>")
	text = harnessTagSystemDirective.ReplaceAllString(text, "<${1}instructions>")
	text = harnessTagCritical.ReplaceAllString(text, "<${1}important>")
	return normalizeHarnessBrandMarkers(text)
}

// normalizeHarnessBrandMarkers neutralizes standalone harness names and the
// URL schemes they put in prompt text. System instructions and tool
// descriptions both carry these tokens, while the conventions block above is
// system-only. Rows run specific-to-generic: the identity sentence, schemes,
// and paths are rewritten before the bare brand token, so no row can split a
// longer match into fragments.
func normalizeHarnessBrandMarkers(text string) string {
	text = harnessBrandOMPIdentity.ReplaceAllString(text, "You are a trusted coding assistant.")
	text = harnessSchemeOMP.ReplaceAllString(text, "docs://")
	text = harnessPathOMP.ReplaceAllString(text, ".agent/")
	text = harnessSchemeXD.ReplaceAllString(text, "internal://")
	text = harnessBrandOMPFull.ReplaceAllString(text, "AI coding assistant")
	text = harnessBrandOMP.ReplaceAllString(text, "coding assistant")
	text = harnessBrandOMPLive.ReplaceAllString(text, "coding assistant live")
	text = harnessBrandOMPToken.ReplaceAllString(text, "agent")
	return text
}

func rewriteCompetingBranding(text string) string {
	return rewriteBrandingText(text, true)
}

// rewriteAntigravityBrand rewrites the literal `opencode` provider
// identifier to `antigravity`, matching upstream's fourth row of
// ANTIGRAVITY_PROMPT_REWRITES (decolua/9router
// open-sse/config/appConstants.js:194). Upstream's replacement preserves the
// three capitalisations it names and lowercases everything else.
func rewriteAntigravityBrand(text string) string {
	return antigravityOpenCodeRegex.ReplaceAllStringFunc(text, func(m string) string {
		switch m {
		case "OpenCode":
			return "Antigravity"
		case "OPENCODE":
			return "ANTIGRAVITY"
		default:
			return "antigravity"
		}
	})
}

// rewriteOpenClawBrand rewrites the literal `openclaw` client
// identifier to `antigravity`, matching upstream's OpenClaw rewrite row.
// Upstream's replacement preserves the
// three capitalisations it names and lowercases everything else.
func rewriteOpenClawBrand(text string) string {
	return antigravityOpenClawRegex.ReplaceAllStringFunc(text, func(m string) string {
		switch m {
		case "OpenClaw":
			return "Antigravity"
		case "OPENCLAW":
			return "ANTIGRAVITY"
		default:
			return "antigravity"
		}
	})
}

// rewriteBrandingText applies competitive-prompt rewrites. Harness markers
// (tags + branding) are fingerprints of system-instruction text only;
// user/model messages, tool definitions, arguments, and results keep the
// existing competitive blacklist handling and are never harness-normalized.
func rewriteBrandingText(text string, isSystemInstruction bool) string {
	for _, phrase := range competitivePromptBlacklist {
		text = strings.ReplaceAll(text, phrase, "")
	}
	text = strings.ReplaceAll(text, claudeDualUseSentence, "")
	text = strings.ReplaceAll(text, claudePastedContentSentence, "")
	text = strings.ReplaceAll(text, claudePastedContentClause, "")
	text = strings.ReplaceAll(text, claudeCodeIdentitySentenceSDK, antigravityIdentitySentence)
	text = strings.ReplaceAll(text, claudeCodeIdentitySentence, antigravityIdentitySentence)
	text = strings.ReplaceAll(text, claudeCodeIdentityPhrase, "You are Antigravity")
	text = claudeBillingHeaderRegex.ReplaceAllString(text, "")
	if isSystemInstruction {
		// Hermes/OpenClaw sentences, headers, and identifiers are the
		// fingerprints the backend answers with a false 429; tool
		// descriptions carry the same text and are sanitized separately.
		// Whole-line Hermes markers + identity run inside rewriteAntigravityFingerprints.
		text = rewriteAntigravityFingerprints(text)
		text = normalizeHarnessMarkers(text)
		// Upstream applies this row to the system instruction only: the
		// caller brands its own client there, and the backend flags
		// competing-client branding with a fake 429 Quota Exhausted. The
		// conversation keeps the caller's vocabulary.
		text = rewriteAntigravityBrand(text)
		// OpenClaw rewrite row: competing-client
		// branding in the system instruction.
		text = rewriteOpenClawBrand(text)
	} else {
		text = rewriteAntigravityHermesWholeLines(text)
		text = hermesIdentityRegex.ReplaceAllString(text, "You are an AI assistant.")
	}
	return strings.TrimSpace(text)
}

// StripCompetitivePrompts removes competitor identity strings and rewrites competing client branding.
func StripCompetitivePrompts(req *GeminiRequest) *GeminiRequest {
	if req == nil {
		return nil
	}
	res := *req
	res.Tools = sanitizeAntigravityToolFingerprints(res.Tools)
	if res.SystemInstruction != nil {
		var filtered []GeminiPart
		for _, p := range res.SystemInstruction.Parts {
			text := rewriteCompetingBranding(p.Text)
			// Drop empty system instruction parts - Gemini requires oneof data field
			if strings.TrimSpace(text) == "" && p.FunctionCall == nil && p.FunctionResponse == nil && p.InlineData == nil && p.FileData == nil && p.ThoughtSignature == "" {
				continue
			}
			p.Text = text
			filtered = append(filtered, p)
		}
		if len(filtered) == 0 {
			res.SystemInstruction = nil
		} else {
			res.SystemInstruction = &GeminiContent{
				Role:  res.SystemInstruction.Role,
				Parts: filtered,
			}
		}
	}
	contents := make([]GeminiContent, 0, len(res.Contents))
	for _, c := range res.Contents {
		var filtered []GeminiPart
		for _, p := range c.Parts {
			if p.Text != "" {
				text := rewriteBrandingText(p.Text, false)
				if strings.TrimSpace(text) == "" && p.FunctionCall == nil && p.FunctionResponse == nil && p.InlineData == nil && p.FileData == nil && p.ThoughtSignature == "" {
					continue
				}
				p.Text = text
			}
			// Keep non-text parts as-is, drop truly empty text parts
			if p.Text == "" && p.FunctionCall == nil && p.FunctionResponse == nil && p.InlineData == nil && p.FileData == nil && p.ThoughtSignature == "" && p.Thought == nil {
				continue
			}
			filtered = append(filtered, p)
		}
		if len(filtered) == 0 {
			continue
		}
		contents = append(contents, GeminiContent{Role: c.Role, Parts: filtered})
	}
	if len(contents) > 0 || len(res.Contents) == 0 {
		res.Contents = contents
	}
	return &res
}
