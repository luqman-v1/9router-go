package providers

import (
	json "encoding/json/v2"
	"os"
	"slices"
	"testing"
)

// upstreamLevelsFixtureVersion is the upstream tag the fixture was captured
// from. The fixture is the only guard on the whole resolver, so a stale capture
// makes the test pass while the code is wrong — that is exactly what happened
// once: the v0.5.91 MiMo pattern rows were missing here and the fixture pinned
// the older v0.5.86 values, so 15 (provider, model) pairs diverged unnoticed.
// When upstream moves, re-capture and bump this:
//
//	DUMP_CATALOG_PAIRS=testdata/catalog_pairs.json \
//	  go test ./internal/providers/ -run TestDumpCatalogPairs -count=1
//	node scripts/gen-thinking-levels.mjs <upstream-checkout> v0.5.99 \
//	  internal/providers/testdata/catalog_pairs.json
const upstreamLevelsFixtureVersion = "v0.5.109"

// pendingUpstreamDivergences lists (provider, model) pairs where the Go
// resolver intentionally answers differently from the captured tag. Each entry
// names why, so the exemption can be deleted the moment it no longer holds.
//
// decolua/9router#4614 hoists the provider-qualified codebuddy-cn rows above
// the unqualified `*deepseek-v4.*` glob, which changes what
// codebuddy-cn/deepseek-v4.1-flash resolves to: the tag's answer is the
// generic set, the PR's is codebuddy-cn's published set.
var pendingUpstreamDivergences = map[string]map[string][]string{
	// Groq gpt-oss accepts only low|medium|high (probed live: minimal/xhigh/auto/none/max
	// all answer 400). Upstream still advertises the openai format default
	// [none..xhigh] for groq/gpt-oss, so the picker would offer levels Groq
	// rejects. Go-intentional divergence, not pending.
	"groq": {
		"openai/gpt-oss-120b": {"low", "medium", "high"},
	},
	// Upstream #4614 also dropped glm-5v-turbo / kimi-k2.7 / kimi-k2.6 from
	// the codebuddy-cn capability table, and v0.5.99 keeps them dropped. Go
	// keeps the rows so a saved combo naming one stays routable, which leaves
	// it on the openai format default instead of the zai/kimi set upstream
	// no longer publishes for them. See the comment on those rows in
	// capabilities.go. These are Go-intentional, not pending.
	"codebuddy-cn": {
		"deepseek-v4.1-flash": {"low", "high", "max"},
		"glm-5v-turbo":        {"minimal", "low", "medium", "high", "xhigh"},
		"kimi-k2.7":           {"minimal", "low", "medium", "high", "xhigh"},
		"kimi-k2.6":           {"minimal", "low", "medium", "high", "xhigh"},
	},
	// The nvidia provider rows (nemotron reasoning models on the openai wire)
	// landed upstream after the v0.5.109 capture: the tag had no nvidia block,
	// so the fixture recorded the *nemotron* pattern's base set. Master
	// v0.5.119 declares thinkingFormat "openai" for these ids and resolves the
	// full openai set — verified by running upstream getThinkingLevels. Go
	// mirrors master; the exemption goes away at the next fixture re-capture.
	"nvidia": {
		"nvidia/nemotron-3-ultra-550b-a55b": {"none", "minimal", "low", "medium", "high", "xhigh"},
	},
	// Upstream has no agnes entry in capabilities.js at all, so it publishes
	// no reasoning levels for the provider. Go declares agnes-3.0-pro and
	// agnes-3.0-flash as reasoning models (they stream reasoning_content), so
	// the picker offers the openai format default. Publishing reasoning to a
	// client that would rather have no levels is a worse outcome than
	// diverging here.
	"agnes": {
		"agnes-3.0-pro":   {"none", "minimal", "low", "medium", "high", "xhigh"},
		"agnes-3.0-flash": {"none", "minimal", "low", "medium", "high", "xhigh"},
	},
	// Gemini 3.6/3.7/3.8 answers 400 "Thinking level MINIMAL is not supported for this
	// model" to a thinkingLevel minimal — probed live through the antigravity
	// lane (the tiered ids carry the tier in the model id and LOW is the
	// floor), the same rejection Gemini 4 Argon gave before its pattern row.
	// v0.5.109 still advertises minimal for the family, so every lane serving
	// the model diverges. These are Go-intentional, not pending.
	"antigravity": {
		"gemini-3.8-flash":        {"low", "medium", "high"},
		"gemini-3.8-flash-low":    {"low", "medium", "high"},
		"gemini-3.8-flash-medium": {"low", "medium", "high"},
		"gemini-3.8-flash-high":   {"low", "medium", "high"},
		"gemini-3.7-flash":        {"low", "medium", "high"},
		"gemini-3.7-flash-low":    {"low", "medium", "high"},
		"gemini-3.7-flash-medium": {"low", "medium", "high"},
		"gemini-3.7-flash-high":   {"low", "medium", "high"},
		"gemini-3.6-flash":        {"low", "medium", "high"},
		"gemini-3.6-flash-low":    {"low", "medium", "high"},
		"gemini-3.6-flash-medium": {"low", "medium", "high"},
		"gemini-3.6-flash-high":   {"low", "medium", "high"},
	},
	"ag": {
		"gemini-3.8-flash":        {"low", "medium", "high"},
		"gemini-3.8-flash-low":    {"low", "medium", "high"},
		"gemini-3.8-flash-medium": {"low", "medium", "high"},
		"gemini-3.8-flash-high":   {"low", "medium", "high"},
		"gemini-3.7-flash":        {"low", "medium", "high"},
		"gemini-3.7-flash-low":    {"low", "medium", "high"},
		"gemini-3.7-flash-medium": {"low", "medium", "high"},
		"gemini-3.7-flash-high":   {"low", "medium", "high"},
		"gemini-3.6-flash":        {"low", "medium", "high"},
		"gemini-3.6-flash-low":    {"low", "medium", "high"},
		"gemini-3.6-flash-medium": {"low", "medium", "high"},
		"gemini-3.6-flash-high":   {"low", "medium", "high"},
	},
	"gemini": {
		"gemini-3.8-flash": {"low", "medium", "high"},
		"gemini-3.7-flash": {"low", "medium", "high"},
		"gemini-3.6-flash": {"low", "medium", "high"},
	},
	"github": {
		"gemini-3.8-flash": {"low", "medium", "high"},
		"gemini-3.7-flash": {"low", "medium", "high"},
		"gemini-3.6-flash": {"low", "medium", "high"},
		// Upstream f3e1f716 sets thinkingCanDisable:false on the dotted
		// claude-opus-5.5 ids (thinking can't be switched off), so the
		// picker drops "none". The v0.5.109 fixture predates that commit.
		"claude-opus-5.5": {"low", "medium", "high", "xhigh", "max"},
	},
	"gh": {
		"gemini-3.8-flash": {"low", "medium", "high"},
		"gemini-3.7-flash": {"low", "medium", "high"},
		"gemini-3.6-flash": {"low", "medium", "high"},
		"claude-opus-5.5":  {"low", "medium", "high", "xhigh", "max"},
	},
	// Token Harbor (th/thh) serves the same dotted claude-opus-5.5 from the
	// upstream catalog; see the github note above.
	"tokenharbor": {
		"claude-opus-5.5": {"low", "medium", "high", "xhigh", "max"},
	},
	"bedrock": {
		"us.anthropic.claude-fable-5": {"low", "medium", "high", "xhigh", "max"},
	},
	"br": {
		"us.anthropic.claude-fable-5": {"low", "medium", "high", "xhigh", "max"},
	},
	"ocz": {
		"gemini-3.8-flash":                {"low", "medium", "high"},
		"gemini-3.7-flash":                {"low", "medium", "high"},
		"gemini-3.6-flash":                {"low", "medium", "high"},
		"muse-spark-1.2-contributor-free": {"minimal", "low", "medium", "high", "xhigh"},
		"muse-spark-1.3-contributor-free": {"minimal", "low", "medium", "high", "xhigh"},
		"muse-spark-1.3":                  {"minimal", "low", "medium", "high", "xhigh"},
	},
	"ocg": {
		"muse-spark-1.2-contributor": {"minimal", "low", "medium", "high", "xhigh"},
		"muse-spark-1.3-contributor": {"minimal", "low", "medium", "high", "xhigh"},
		// Alias lanes resolve the canonical lane's qualified pattern rows; see the
		// alias-lane note at the bottom of this map.
		"glm-5.3-flash": {"minimal", "low", "medium", "high", "xhigh"},
	},
	"muse": {
		"muse-spark-1.2-contributor": {"minimal", "low", "medium", "high", "xhigh"},
		"muse-spark-1.3-contributor": {"minimal", "low", "medium", "high", "xhigh"},
		"muse-spark-1.3":             {"minimal", "low", "medium", "high", "xhigh"},
	},
	// gemini-web: the Go override (providerCapabilities["gemini-web"]) narrows
	// the site surface deliberately — the composer has no thinking toggle the
	// executor can set, and its Lite models publish no reasoning level. The
	// upstream rows advertise the API surface's levels, which the site cannot
	// honour. These are Go-intentional, not pending.
	"gemini-web": {
		"gemini-pro":            {"minimal", "low", "medium", "high"},
		"gemini-flash":          {"minimal", "low", "medium", "high"},
		"gemini-argon":          {"low", "medium", "high"},
		"gemini-3.7-flash":      {"low", "medium", "high"},
		"gemini-3.6-flash":      {"low", "medium", "high"},
		"gemini-3.1-flash-lite": nil,
	},
	// Muse-spark contributor models reject reasoning disablement upstream
	// ("Reasoning is mandatory for this endpoint"), so Go declares
	// ThinkingCanDisable=false and the level list drops "none". Upstream
	// capabilities.js omits the flag; converge if upstream adds it.
	"opencode": {
		"muse-spark-1.2-contributor-free": {"minimal", "low", "medium", "high", "xhigh"},
		"muse-spark-1.3-contributor-free": {"minimal", "low", "medium", "high", "xhigh"},
	},
	"opencode-go": {
		"muse-spark-1.2-contributor": {"minimal", "low", "medium", "high", "xhigh"},
		"muse-spark-1.3-contributor": {"minimal", "low", "medium", "high", "xhigh"},
	},
	"opencode-zen": {
		"gemini-3.8-flash":                {"low", "medium", "high"},
		"gemini-3.7-flash":                {"low", "medium", "high"},
		"gemini-3.6-flash":                {"low", "medium", "high"},
		"muse-spark-1.2-contributor-free": {"minimal", "low", "medium", "high", "xhigh"},
		"muse-spark-1.3-contributor-free": {"minimal", "low", "medium", "high", "xhigh"},
		"muse-spark-1.3":                  {"minimal", "low", "medium", "high", "xhigh"},
	},
	// opencode-acp: the ACP lane's rows restate the modality/thinking flags
	// the sibling lanes' canonical rows declare, but v0.5.109 has no
	// opencode-acp knowledge at all — upstream resolves these ids through the
	// generic model patterns, which know nothing about the lane. The hy4/
	// iceman/muse-ember ids get their reasoning declaration from the global
	// exact rows (upstream #2690 landed them after the capture), the nemotron
	// ids declare the openai wire like master v0.5.119 does for the family
	// (see the nvidia note), and mimo mirrors the opencode lane's probed
	// dialect (the full OpenAI enum, disable allowed) instead of the vendor
	// mimo shape the generic pattern falls back to.
	"opencode-acp": {
		"hy4-flash-free":              {"none", "minimal", "low", "medium", "high", "xhigh"},
		"iceman-free":                 {"none", "minimal", "low", "medium", "high", "xhigh"},
		"mimo-v2.6-flash-free":        {"none", "low", "medium", "high", "xhigh"},
		"muse-ember-1.1-free":         {"minimal", "low", "medium", "high", "xhigh"},
		"nemotron-3.5-lightning-free": {"none", "minimal", "low", "medium", "high", "xhigh"},
		"nemotron-3.5-super-vl-free":  {"none", "minimal", "low", "medium", "high", "xhigh"},
	},
	"oc": {
		"muse-spark-1.2-contributor-free": {"minimal", "low", "medium", "high", "xhigh"},
		"muse-spark-1.3-contributor-free": {"minimal", "low", "medium", "high", "xhigh"},
	},
	"sumopod": {
		"gemini/gemini-3.8-flash": {"low", "medium", "high"},
		"gemini/gemini-3.7-flash": {"low", "medium", "high"},
		"gemini/gemini-3.6-flash": {"low", "medium", "high"},
	},
	"tokenrouter": {
		"google/gemini-3.8-flash": {"low", "medium", "high"},
		"google/gemini-3.7-flash": {"low", "medium", "high"},
		"google/gemini-3.6-flash": {"low", "medium", "high"},
	},
	// Alias lanes resolve their canonical lane's provider-qualified pattern
	// rows (GetThinkingLevels matches entry.Provider against ResolveAlias),
	// while the v0.5.109 capture resolved aliases with raw-provider matching,
	// which knows no qualified rows — every alias pair below fell to the
	// format default or an unqualified pattern there. Go-intentional: the
	// alias prefix is the same lane as its canonical id.
	"cbai": {
		"deepseek-v4-pro": {"low", "high", "xhigh"},
	},
	"cbcn": {
		"deepseek-v4-pro":     {"low", "high", "xhigh"},
		"deepseek-v4.1-flash": {"low", "high", "max"},
		"glm-5.1":             {"minimal", "low", "medium", "high", "xhigh"},
		"glm-5.2":             {"high", "xhigh"},
		"glm-5.3":             {"low", "high", "max"},
		"glm-5.3-flash":       {"low", "high", "max"},
		"glm-5v-turbo":        {"minimal", "low", "medium", "high", "xhigh"},
		"hy3":                 {"low", "high"},
		"hy4-preview":         {"high"},
		"kimi-k2.6":           {"minimal", "low", "medium", "high", "xhigh"},
		"kimi-k2.7":           {"minimal", "low", "medium", "high", "xhigh"},
		"kimi-k3-1":           {"minimal", "low", "medium", "high", "xhigh"},
		"minimax-m3":          {"minimal", "low", "medium", "high", "xhigh"},
	},
	"cx": {
		"gpt-5.6-luna":         {"none", "minimal", "low", "medium", "high", "xhigh", "max"},
		"gpt-5.6-luna-review":  {"none", "minimal", "low", "medium", "high", "xhigh", "max"},
		"gpt-5.6-luna[1m]":     {"none", "minimal", "low", "medium", "high", "xhigh", "max"},
		"gpt-5.6-sol":          {"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"},
		"gpt-5.6-sol-review":   {"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"},
		"gpt-5.6-sol[1m]":      {"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"},
		"gpt-5.6-terra":        {"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"},
		"gpt-5.6-terra-review": {"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"},
		"gpt-5.6-terra[1m]":    {"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"},
		"gpt-6-astra":          {"none", "minimal", "low", "medium", "high", "xhigh", "max"},
		"gpt-6-astra[1m]":      {"none", "minimal", "low", "medium", "high", "xhigh", "max"},
		"gpt-6-luna":           {"none", "minimal", "low", "medium", "high", "xhigh", "max"},
		"gpt-6-luna[1m]":       {"none", "minimal", "low", "medium", "high", "xhigh", "max"},
		"gpt-6-sol":            {"none", "minimal", "low", "medium", "high", "xhigh", "max"},
		"gpt-6-sol[1m]":        {"none", "minimal", "low", "medium", "high", "xhigh", "max"},
		"gpt-6.1-sol":          {"none", "minimal", "low", "medium", "high", "xhigh", "max"},
	},
	"qd": {
		"dfmodel":      {"none", "low", "medium", "high"},
		"dmodel":       {"none", "low", "medium", "high"},
		"gfmodel":      {"none", "low", "medium", "high"},
		"gmodel":       {"none", "low", "medium", "high"},
		"qfmodel":      {"none", "low", "medium", "high"},
		"qmodel_38max": {"none", "low", "medium", "high"},
		"ultimate":     {"none", "low", "medium", "high"},
	},
	"qdcn": {
		"dfmodel":      {"none", "low", "medium", "high"},
		"dmodel":       {"none", "low", "medium", "high"},
		"gfmodel":      {"none", "low", "medium", "high"},
		"gmodel":       {"none", "low", "medium", "high"},
		"qfmodel":      {"none", "low", "medium", "high"},
		"qmodel_38max": {"none", "low", "medium", "high"},
		"ultimate":     {"none", "low", "medium", "high"},
	},
}

// divergentFromPending reports whether a mismatch is one of the documented
// pending-PR divergences, in which case it is expected rather than a failure.
func divergentFromPending(provider, model string, got []string) bool {
	want, ok := pendingUpstreamDivergences[provider][model]
	return ok && slices.Equal(got, want)
}

// upstreamLevelsFixture is what open-sse/providers/thinkingLevels.js returns for
// every (provider, model) pair in the Go model catalog, captured from the
// upstream checkout. It pins the port against the real implementation instead of
// a hand-written subset.
var upstreamLevelsFixture = "testdata/thinking_levels.json"

type thinkingLevelsFixture struct {
	UpstreamVersion string                         `json:"upstreamVersion"`
	Models          map[string]map[string][]string `json:"models"`
}

// TestGetThinkingLevels_MatchesUpstreamFixture compares the Go resolver against
// the upstream one for the whole catalog. A diff here means a level set, pattern
// row or capability declaration drifted; the dashboard picker would then offer a
// level the provider rejects, or hide one it accepts.
func TestGetThinkingLevels_MatchesUpstreamFixture(t *testing.T) {
	raw, err := os.ReadFile(upstreamLevelsFixture)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var fixture thinkingLevelsFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	if fixture.UpstreamVersion != upstreamLevelsFixtureVersion {
		t.Fatalf("fixture captured from %s, test expects %s — re-capture it",
			fixture.UpstreamVersion, upstreamLevelsFixtureVersion)
	}
	want := fixture.Models

	var checked, mismatched int
	pending := make([]string, 0, 8)
	for provider, models := range want {
		for model, wantLevels := range models {
			checked++
			InvalidateCapabilitiesCache()
			got := GetThinkingLevels(provider, model)

			if slices.Equal(got, wantLevels) {
				continue
			}
			if divergentFromPending(provider, model, got) {
				pending = append(pending, provider+"/"+model)
				continue
			}
			mismatched++
			if mismatched <= 20 {
				t.Errorf("%s/%s: got %v, upstream %v", provider, model, got, wantLevels)
			}
		}
	}

	if mismatched > 0 {
		t.Errorf("%d of %d (provider, model) pairs diverge from upstream", mismatched, checked)
	}
	if len(pending) > 0 {
		t.Logf("%d pair(s) intentionally ahead of %s, pending an upstream merge: %v",
			len(pending), upstreamLevelsFixtureVersion, pending)
	}
	t.Logf("verified %d (provider, model) pairs against %s", checked, upstreamLevelsFixture)
}
