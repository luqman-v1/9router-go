package thinking

import (
	"strings"

	"9router/proxy/internal/providers"
)

// writerCtx carries what a per-format writer needs: the body to write into,
// the intent (already clamped to minimal when the model cannot disable), and
// the capability facts the dialect depends on.
type writerCtx struct {
	body       map[string]any
	eff        *Intent
	none       bool
	canDisable bool
	supported  []string
	display    string
	caps       providers.Capabilities
	provider   string
	model      string
}

// formatWriters maps a thinking format to the writer that emits its dialect.
// Port of the applyFormat switch in open-sse/translator/concerns/thinkingUnified.js.
var formatWriters = map[string]func(*writerCtx){
	"openai":           writeOpenAI,
	"openai-responses": writeOpenAIResponses,
	"claude-adaptive":  writeClaudeAdaptive,
	"claude-budget":    writeClaudeBudget,
	"gemini-level":     writeGeminiLevel,
	"gemini-budget":    writeGeminiBudget,
	"zai":              writeZai,
	"qwen":             writeQwen,
	"deepseek":         writeDeepseek,
	"kimi":             writeKimi,
	"minimax":          writeMinimax,
	"hunyuan":          writeHunyuan,
	"step":             writeStep,
	"tokenrouter":      writeTokenRouter,
	"kiro":             writeKiro,
	"commandcode":      writeCommandcode,
}

func writeOpenAI(c *writerCtx) {
	if c.none && c.canDisable {
		c.body["reasoning_effort"] = "none"
		return
	}
	lvl := ToLevel(c.eff)
	if lvl != "" {
		c.body["reasoning_effort"] = openAILevelFor(lvl, c.supported)
	}
	applyOpenAIOutputFloor(c, lvl)
}

// applyOpenAIOutputFloor ensures the level-sized output floor for the
// OpenAI wire. A model that cannot disable thinking spends reasoning
// inside max_completion_tokens, and a client budget that is too small is
// eaten whole by reasoning before any answer is produced. The raise
// honours max_tokens first (OpenAI's legacy spelling, which cannot
// coexist with max_completion_tokens upstream — fallback.go drops the
// loser), then max_completion_tokens. When the client sent neither,
// max_tokens is written: it is the canonical name on the Chat Completions
// wire this dialect targets. Disabled requests never reach here (the
// early return above), so an explicit none on a model that can disable
// keeps the client's small budget untouched. The floor is level budget
// + headroom, capped at caps.MaxOutput — the same shape as the Claude
// floor in ensureClaudeOutputFloor.
func applyOpenAIOutputFloor(c *writerCtx, lvl string) {
	floor := BudgetForLevel(lvl) + claudeThinkingOutputHeadroom
	if floor <= 0 {
		return
	}
	limit := floor
	if c.caps.MaxOutput > 0 && c.caps.MaxOutput < limit {
		limit = c.caps.MaxOutput
	}
	sent := false
	for _, field := range []string{"max_tokens", "max_completion_tokens"} {
		cur, ok := numberField(c.body[field])
		if !ok {
			continue
		}
		sent = true
		if cur < limit {
			c.body[field] = limit
		}
	}
	if !sent {
		c.body["max_tokens"] = limit
	}
}

// writeOpenAIResponses emits the Responses dialect: reasoning nests effort
// under {effort,summary}, because a top-level reasoning_effort is rejected by
// strict upstreams. none omits the field.
func writeOpenAIResponses(c *writerCtx) {
	if c.none && c.canDisable {
		delete(c.body, "reasoning")
		return
	}
	lvl := ToLevel(c.eff)
	if lvl != "" {
		cur, _ := c.body["reasoning"].(map[string]any)
		if cur == nil {
			cur = map[string]any{}
		}
		cur["effort"] = openAILevelFor(lvl, c.supported)
		if _, ok := cur["summary"]; !ok {
			cur["summary"] = "auto"
		}
		c.body["reasoning"] = cur
	}
	delete(c.body, "reasoning_effort")
	applyOpenAIResponsesOutputFloor(c, lvl)
}

// applyOpenAIResponsesOutputFloor ensures the level-sized output floor
// for the Responses wire. Reasoning on the Responses API is billed out of
// max_output_tokens, and a client budget that is too small is eaten whole
// by reasoning before any answer is produced. The raise honours
// max_output_tokens when the client sent it, falling back to max_tokens —
// responses_request.go maps the former onto the latter before dispatch,
// so whichever the client used, only that spelling is raised. The floor
// is level budget + headroom, capped at caps.MaxOutput, matching
// applyOpenAIOutputFloor. Disabled requests never reach here (the early
// return above).
func applyOpenAIResponsesOutputFloor(c *writerCtx, lvl string) {
	floor := BudgetForLevel(lvl) + claudeThinkingOutputHeadroom
	if floor <= 0 {
		return
	}
	limit := floor
	if c.caps.MaxOutput > 0 && c.caps.MaxOutput < limit {
		limit = c.caps.MaxOutput
	}
	sent := false
	for _, field := range []string{"max_output_tokens", "max_tokens"} {
		cur, ok := numberField(c.body[field])
		if !ok {
			continue
		}
		sent = true
		if cur < limit {
			c.body[field] = limit
		}
	}
	if !sent {
		c.body["max_output_tokens"] = limit
	}
}

func writeClaudeAdaptive(c *writerCtx) {
	if c.none && c.canDisable {
		c.body["thinking"] = map[string]any{"type": "disabled"}
		return
	}
	// Models that can disable thinking need the explicit adaptive switch.
	// Permanently adaptive models such as Fable 5.1 accept effort directly. Claude
	// ones still get the switch when it carries a requested display: display
	// defaults to "omitted" there, so dropping it hides the thinking text. A
	// thinking-off request (clamped to minimal) asks for no thinking text.
	// Port of decolua/9router f3e1f716 thinkingUnified.js applyFormat claude-adaptive.
	lvl := ToLevel(c.eff)
	if c.canDisable {
		c.body["thinking"] = withDisplay(map[string]any{"type": "adaptive"}, c.display)
	} else if c.display != "" && lvl != "minimal" && strings.Contains(strings.ToLower(c.model), "claude") {
		c.body["thinking"] = map[string]any{"type": "adaptive", "display": normalizeDisplay(c.display)}
	} else {
		delete(c.body, "thinking")
	}
	effort := "high"
	switch lvl {
	case "minimal":
		effort = "low"
	case "auto":
		// "auto" asks the upstream to decide; the adaptive dialect names it high.
	default:
		effort = levelFor(lvl, c.supported)
	}
	c.body["output_config"] = map[string]any{"effort": effort}
	// Reasoning runs inside max_tokens, and an adaptive spend is open-ended:
	// on a model that cannot disable it (MiniMax-M3.1-Flash, Fable 5.1) a
	// small client max_tokens is eaten whole by reasoning, so the answer
	// never starts and the client reads finish_reason "length" with no text
	// (OMP's compaction snapshot then retries 3x and gives up). Ensure a
	// level-sized output floor, capped at the model's own output limit.
	if floor := BudgetForLevel(effort) + claudeThinkingOutputHeadroom; floor > 0 {
		ensureClaudeOutputFloor(c.body, floor, c.caps)
	}
}

// ensureClaudeOutputFloor raises the client's output budget to
// min(floor, caps.MaxOutput) when it is absent or smaller. All three
// output spellings are honoured: max_tokens, max_completion_tokens and
// max_output_tokens are the same budget in different dialects, so the
// raise must win whichever one the client set — and only that one. When
// the client sent none of them, max_tokens is the one to raise: it is
// the Claude Messages canonical. A disabled request never reaches here
// (the early return above).
func ensureClaudeOutputFloor(body map[string]any, floor int, caps providers.Capabilities) {
	limit := floor
	if caps.MaxOutput > 0 && caps.MaxOutput < limit {
		limit = caps.MaxOutput
	}
	sent := false
	for _, field := range []string{"max_tokens", "max_completion_tokens", "max_output_tokens"} {
		cur, ok := numberField(body[field])
		if !ok {
			continue
		}
		sent = true
		if cur < limit {
			body[field] = limit
		}
	}
	if !sent {
		body["max_tokens"] = limit
	}
}

// claudeThinkingOutputHeadroom is the room left for the visible answer when
// max_tokens is raised to fit a thinking budget (upstream
// open-sse/translator/formats/maxTokens.js).
const claudeThinkingOutputHeadroom = 1024

// Applied to the claude-budget writer's budget floor: a budget is a floor on
// reasoning, never the answer that follows it, so the output needs the same
// headroom the adaptive writer ensures for an effort.
func ensureClaudeBudgetOutputFloor(body map[string]any, budget int, caps providers.Capabilities) {
	ensureClaudeOutputFloor(body, budget+claudeThinkingOutputHeadroom, caps)
}

func writeClaudeBudget(c *writerCtx) {
	if c.none && c.canDisable {
		c.body["thinking"] = map[string]any{"type": "disabled"}
		return
	}
	b, ok := ToBudget(c.eff, c.caps.ThinkingRange)
	if b == -1 {
		c.body["thinking"] = withDisplay(map[string]any{"type": "enabled"}, c.display)
		return
	}
	if !ok || b <= 0 {
		b = 8192
	}
	// The Messages API rejects a budget below its floor ("thinking.budget_tokens:
	// must be >= 1024"), so the smallest budget it accepts is the floor here.
	// The none→minimal clamp feeds this writer too, and a 512 there is a 400.
	if b < ClaudeMinThinkingBudget {
		b = ClaudeMinThinkingBudget
	}
	c.body["thinking"] = withDisplay(map[string]any{"type": "enabled", "budget_tokens": b}, c.display)
	// A budget caps thinking, never the answer: keep the same output floor
	// the adaptive writer ensures, so a small max_tokens is not spent
	// entirely inside reasoning. Uses the resolved budget, so the floor
	// tracks it.
	ensureClaudeBudgetOutputFloor(c.body, b, c.caps)
}

func writeGeminiLevel(c *writerCtx) {
	tc, floor := GeminiConfig(c.eff, "gemini-level", c.caps, c.supported)
	SetGeminiThinking(c.body, tc)
	if floor > 0 {
		EnsureGeminiOutputFloor(c.body, floor, c.caps)
	}
}

func writeGeminiBudget(c *writerCtx) {
	tc, floor := GeminiConfig(c.eff, "gemini-budget", c.caps, c.supported)
	SetGeminiThinking(c.body, tc)
	if floor > 0 {
		EnsureGeminiOutputFloor(c.body, floor, c.caps)
	}
}

// writeZai emits the Z.ai dialect: Z.ai ignores thinking.disabled, so
// enable_thinking:false is the only way to switch thinking off.
func writeZai(c *writerCtx) {
	if c.none && c.canDisable {
		c.body["enable_thinking"] = false
		delete(c.body, "thinking")
		return
	}
	c.body["thinking"] = map[string]any{"type": "enabled"}
	// reasoning_effort read only from GLM-5.2 onward (older ignore it).
	if !c.caps.ThinkingEffortSupported {
		return
	}
	switch lvl := ToLevel(c.eff); lvl {
	case "low", "minimal":
		c.body["reasoning_effort"] = "low"
	case "high", "medium":
		c.body["reasoning_effort"] = "high"
	default:
		c.body["reasoning_effort"] = "max"
	}
}

func writeQwen(c *writerCtx) {
	if c.none && c.canDisable {
		c.body["enable_thinking"] = false
		return
	}
	c.body["enable_thinking"] = true
	if b, ok := ToBudget(c.eff, c.caps.ThinkingRange); ok && b > 0 {
		c.body["thinking_budget"] = b
	}
}

func writeDeepseek(c *writerCtx) {
	if c.none && c.canDisable {
		c.body["thinking"] = map[string]any{"type": "disabled"}
		return
	}
	th := map[string]any{"type": "enabled"}
	if strings.HasPrefix(c.provider, "openai-compatible-") && c.eff != nil && c.eff.Mode == ModeBudget && c.eff.Budget > 0 {
		th["budget_tokens"] = c.eff.Budget
	}
	c.body["thinking"] = th
	lvl := ToLevel(c.eff)
	want := "high"
	if lvl == "xhigh" || lvl == "max" {
		want = "max"
	}
	// Some backends 400 on "max" — clamp when levels exclude it.
	if want == "max" && len(c.supported) > 0 && !containsLevel(c.supported, "max") {
		want = "high"
	}
	c.body["reasoning_effort"] = want
}

func writeKimi(c *writerCtx) {
	if c.none && c.canDisable {
		c.body["thinking"] = map[string]any{"type": "disabled"}
		return
	}
	if e := ToKimiReasoningEffort(c.eff); e != "" {
		c.body["reasoning_effort"] = e
	}
}

// writeMinimax emits the MiniMax dialect: M3 is adaptive, M2.x cannot
// disable (the clamp above covers that case).
func writeMinimax(c *writerCtx) {
	typ := "adaptive"
	if c.none && c.canDisable {
		typ = "disabled"
	}
	c.body["thinking"] = map[string]any{"type": typ}
}

func writeHunyuan(c *writerCtx) {
	if c.none && c.canDisable {
		c.body["thinking"] = map[string]any{"type": "disabled"}
		return
	}
	b, ok := ToBudget(c.eff, c.caps.ThinkingRange)
	if b == -1 {
		c.body["thinking"] = map[string]any{"type": "enabled"}
		return
	}
	if !ok || b <= 0 {
		b = 8192
	}
	c.body["thinking"] = map[string]any{"type": "enabled", "budget_tokens": b}
}

// writeStep emits nothing on a disable: step models mandate reasoning, so
// omitting the field lets the upstream default apply.
func writeStep(c *writerCtx) {
	if c.none && c.canDisable {
		return
	}
	if lvl := ToLevel(c.eff); lvl != "" {
		lvl = levelFor(lvl, c.supported)
		if lvl == "xhigh" || lvl == "max" {
			lvl = "high"
		}
		c.body["reasoning_effort"] = lvl
	}
}

// writeTokenRouter emits the TokenRouter dialect: its enum is
// low/medium/high/xhigh/max, so "none" and "auto" are omitted. A model that
// cannot disable is not omitted: the clamp already turned the disable into
// the lowest effort, and that effort is what the request carries.
func writeTokenRouter(c *writerCtx) {
	if c.none && c.canDisable {
		return
	}
	if c.eff.Mode == ModeAuto {
		return
	}
	if lvl := ToLevel(c.eff); lvl != "" {
		lvl = knownLevel(lvl)
		// The enum is low/medium/high/xhigh/max: "minimal" is not one of them,
		// and the none→minimal clamp lands here. Its floor is "low".
		if lvl == "minimal" {
			lvl = "low"
		}
		c.body["reasoning_effort"] = lvl
	}
}

// Kiro thinking-budget bounds, from open-sse/config/kiroConstants.js.
const (
	// KiroThinkingBudgetDefault is the budget Kiro itself uses when the client
	// expresses thinking without a size.
	KiroThinkingBudgetDefault = 16000
	// KiroThinkingBudgetMax is the ceiling Kiro ignores or rejects above.
	KiroThinkingBudgetMax = 32000
)

// writeKiro emits the reasoning request as a concrete thinking budget on
// additionalModelRequestFields, the one place the Kiro envelope reads it
// (upstream 3e57bfc2). Kiro answers 200 with no reasoning content when the
// request carries thinking.type "adaptive" or output_config.effort, so an
// enabled budget is the only shape that reaches the client at all.
//
// The OpenAI body carries no Kiro field of its own: internal/translator copies
// this key onto the envelope. Models whose effort path is "reasoning" (GPT-5.6)
// or unsupported (4.5 and older, which reject the fields outright) keep their
// existing behaviour — nothing is injected.
func writeKiro(c *writerCtx) {
	if c.none || providers.ResolveKiroEffortPath(c.model) != "output_config" {
		return
	}
	budget, ok := ToBudget(c.eff, nil)
	if !ok {
		return
	}
	if budget <= 0 {
		// auto: upstream's no-budget sentinel means Kiro's own default.
		budget = KiroThinkingBudgetDefault
	}
	if budget > KiroThinkingBudgetMax {
		budget = KiroThinkingBudgetMax
	}
	c.body["additionalModelRequestFields"] = map[string]any{
		"thinking": map[string]any{"type": "enabled", "budget_tokens": budget},
	}
}

// writeCommandcode emits the CommandCode dialect: the native CLI sends
// reasoning_effort inside the params of the /alpha/generate envelope. Go's
// flat OpenAI body has no params object — buildCommandcodeBody wraps it
// later and copies the whitelisted top-level keys into params — so the field
// is written at the top level.
func writeCommandcode(c *writerCtx) {
	if params, ok := c.body["params"].(map[string]any); ok {
		if c.none && c.canDisable {
			delete(params, "reasoning_effort")
			return
		}
		if lvl := ToLevel(c.eff); lvl != "" {
			params["reasoning_effort"] = levelFor(lvl, c.supported)
		}
		return
	}
	if c.none && c.canDisable {
		return
	}
	if lvl := ToLevel(c.eff); lvl != "" {
		c.body["reasoning_effort"] = levelFor(lvl, c.supported)
	}
}
