package executor

import (
	"fmt"
	"strings"
	"testing"
)

// grokGoldenSampleTools is the fixture the classification golden is recorded
// from: tools chosen to hit every branch of grokToolScore and the
// grokIs* classifiers the scorer leans on.
func grokGoldenSampleTools() []grokClientTool {
	return []grokClientTool{
		{name: "bash", description: "Run a shell command", parameters: map[string]any{"properties": map[string]any{"command": map[string]any{}}}},
		{name: "run_command", description: "Executes terminal commands", parameters: map[string]any{"properties": map[string]any{"cmd": map[string]any{}}}},
		{name: "read_file", description: "Read a file from the filesystem", parameters: map[string]any{"properties": map[string]any{"filePath": map[string]any{}}}},
		{name: "write_file", description: "Write content to a file", parameters: map[string]any{"properties": map[string]any{"filePath": map[string]any{}}}},
		{name: "web_search", description: "Search the web for information", parameters: map[string]any{"properties": map[string]any{"query": map[string]any{}}}},
		{name: "fetch_page", description: "Browse a URL and extract page content", parameters: map[string]any{"properties": map[string]any{"url": map[string]any{}}}},
		{name: "memory_store", description: "Store conversation memories in context", parameters: map[string]any{"properties": map[string]any{"note": map[string]any{}}}},
		{name: "grep_files", description: "Search file contents", parameters: map[string]any{"properties": map[string]any{"search": map[string]any{}}}},
		{name: "delegate_task", description: "Delegate a task to a subagent", parameters: map[string]any{}},
		{name: "plain", description: "Does nothing special"},
	}
}

// grokGoldenClassification renders the full scorer surface over the sample
// tools: per-tool scores for every intent, the picked tool per intent, the
// classifier verdicts and the normalizer/fetch helpers, in a stable order.
func grokGoldenClassification() string {
	intents := []string{"bash", "readFile", "webSearch", "browsePage"}
	var b strings.Builder
	for _, intent := range intents {
		registry := grokToolRegistry{enabled: true, toolsByName: map[string]grokClientTool{}, lastUserText: "please run the command and also fetch https://example.com/docs page"}
		for _, tool := range grokGoldenSampleTools() {
			registry.toolsByName[tool.name] = tool
		}
		fmt.Fprintf(&b, "intent=%s pick=%q\n", intent, grokPickDeclaredTool(intent, registry))
	}
	for _, intent := range intents {
		for _, tool := range grokGoldenSampleTools() {
			fmt.Fprintf(&b, "score intent=%s tool=%s = %d\n", intent, tool.name, grokToolScore(tool, intent, "fetch https://example.com and run command"))
		}
	}
	for _, tool := range grokGoldenSampleTools() {
		fmt.Fprintf(&b, "classify %s: terminal=%v fileRead=%v urlFetch=%v webSearch=%v ctxMem=%v meta=%v order=%d\n",
			tool.name,
			grokIsTerminalTool(tool), grokIsFileReadTool(tool), grokIsUrlFetchTool(tool),
			grokIsWebSearchTool(tool), grokIsContextMemoryTool(tool), grokIsMetaOrInfrastructureTool(tool),
			grokBaseToolOrderScore(tool))
	}
	for _, s := range []string{"run  THE   command", "  spaced\tout\nname ", "fetch https://x.dev page"} {
		fmt.Fprintf(&b, "normalize %q = %q\n", s, grokNormalizeLike(s))
	}
	for _, s := range []string{"https://a.dev", "http://a.dev", "see https page", "no url here", "xhttps://weird"} {
		fmt.Fprintf(&b, "wantsURL %q = %v\n", s, grokWantsURLFetch(s))
	}
	return b.String()
}

// TestGrokClassificationGolden pins the scorer's classification over a sample
// tool set, so the regexp hoisting (issue #2823) provably changes no verdicts.
// The fixture was recorded from pristine main before the hoist.
func TestGrokClassificationGolden(t *testing.T) {
	got := grokGoldenClassification()
	if got != grokGoldenClassificationFixture {
		t.Fatalf("grok classification changed:\n--- want (pristine main)\n%s\n--- got\n%s", grokGoldenClassificationFixture, got)
	}
}

// TestGrokScorerNoInlineCompile pins the perf half: grokToolScore must not
// compile regexps per call. Pristine code compiles up to 9 patterns inside one
// scoring pass, which dominates the allocations.
func TestGrokScorerNoInlineCompile(t *testing.T) {
	tool := grokClientTool{
		name:        "run_command",
		description: "Executes terminal commands and may read files",
		parameters:  map[string]any{"properties": map[string]any{"cmd": map[string]any{}, "filePath": map[string]any{}}},
	}
	grokToolScore(tool, "bash", "run the command") // warm
	allocs := testing.AllocsPerRun(200, func() {
		for _, intent := range []string{"bash", "readFile", "webSearch", "browsePage"} {
			grokToolScore(tool, intent, "fetch https://example.com and run command")
		}
	})
	t.Logf("grokToolScore over 4 intents: %v allocs per pass", allocs)
	if allocs > 120 {
		t.Fatalf("grokToolScore over 4 intents allocates %v times per pass, want <= 120 (inline regexp.MustCompile compiles per call)", allocs)
	}
}
