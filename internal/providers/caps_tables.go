package providers

import "sync"

var DefaultCapabilities = Capabilities{
	Vision:             false,
	PDF:                false,
	AudioInput:         false,
	VideoInput:         false,
	ImageOutput:        false,
	AudioOutput:        false,
	Search:             false,
	Tools:              true,
	Reasoning:          false,
	ThinkingFormat:     "",
	ThinkingCanDisable: nil,
	ThinkingRange:      nil,
}

var modelCapabilities = map[string]Capabilities{
	"claude-opus-5":                  {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000},
	"claude-opus-5-thinking":         {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000},
	"claude-opus-5-agentic":          {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000},
	"claude-opus-5-thinking-agentic": {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000},
	// Opus 5.5 — experimental preview on Kiro (1M context, 2x credits). Dotted ids
	// (GitHub Copilot / Kiro / Token Harbor). GitHub Copilot applies the same
	// Anthropic per-model thinking rules as the dashed ids: it rejects
	// thinking.type "disabled" (400 "thinking.type.disabled is not supported")
	// and forced tool_choice (400). thinkingCanDisable:false is set here and
	// forcedToolChoice:false is read by the Claude request builder to downgrade a
	// forced tool_choice to auto. Port of upstream decolua/9router commit f3e1f716.
	"claude-opus-5.5":                  {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000, ThinkingCanDisable: new(false), ForcedToolChoice: new(false)},
	"claude-opus-5.5-thinking":         {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000, ThinkingCanDisable: new(false), ForcedToolChoice: new(false)},
	"claude-opus-5.5-agentic":          {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000, ThinkingCanDisable: new(false), ForcedToolChoice: new(false)},
	"claude-opus-5.5-thinking-agentic": {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000, ThinkingCanDisable: new(false), ForcedToolChoice: new(false)},
	// Haiku 5.5 is adaptive-only like the rest of the 5.x line (upstream
	// MODEL_CAPABILITIES): the *claude*haiku* budget pattern would 400 on
	// thinking.type.enabled.
	"claude-haiku-5-5": {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000},
	// Sonnet 5.5 dotted id (GitHub Copilot / Kiro / Token Harbor), same model as the
	// dashed rows below. GitHub Copilot applies Anthropic's per-model thinking rules:
	// Sonnet 5.5 takes thinkingOffType "between_tools" in place of "disabled" and
	// rejects forced tool_choice (any/tool). The Claude request builder reads
	// thinkingOffType to rewrite a disabled thinking block, and forcedToolChoice:false
	// to downgrade a forced tool_choice to auto. Port of upstream decolua/9router
	// commit f3e1f716.
	"claude-sonnet-5.5": {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000, ThinkingOffType: "between_tools", ForcedToolChoice: new(false)},

	// Opus 5.5 on Antigravity (upstream v0.5.99, a07ed95b): all five
	// effort spellings, 1M window / 128K output. thinkingCanDisable:false is
	// representable here — without it CanDisableThinking defaults to true and
	// the translator drops thinking on any turn that asked for no reasoning,
	// which Anthropic answers with a 400 on the thinking.type field.
	//
	// forcedToolChoice:false (Capabilities.ForcedToolChoice) marks these
	// models as rejecting tool_choice "any"/forced pinning — a request that
	// forces a tool choice on them is answered with a 400 from the upstream
	// provider. The Claude request builder downgrades the pinned choice.
	"claude-opus-5-5":          {Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ThinkingCanDisable: new(false), ForcedToolChoice: new(false), ContextWindow: 1000000, MaxOutput: 128000},
	"claude-opus-5-5-max":      {Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ThinkingCanDisable: new(false), ForcedToolChoice: new(false), ContextWindow: 1000000, MaxOutput: 128000},
	"claude-opus-5-5-thinking": {Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ThinkingCanDisable: new(false), ForcedToolChoice: new(false), ContextWindow: 1000000, MaxOutput: 128000},
	"claude-opus-5-5-high":     {Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ThinkingCanDisable: new(false), ForcedToolChoice: new(false), ContextWindow: 1000000, MaxOutput: 128000},
	"claude-opus-5-5-medium":   {Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ThinkingCanDisable: new(false), ForcedToolChoice: new(false), ContextWindow: 1000000, MaxOutput: 128000},
	"claude-opus-5-5-low":      {Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ThinkingCanDisable: new(false), ForcedToolChoice: new(false), ContextWindow: 1000000, MaxOutput: 128000},
	// Opus/Sonnet 5.6 (upstream claude.js, v0.6.5 era — #3024): same shape as
	// Opus 5.5 per upstream CLAUDE_5_6_CAPS, and unlike the 5-5 rows above the
	// forcedToolChoice:false half IS expressible (ForcedToolChoice is read by
	// the Claude request builder), so the 5-6 rows carry it.
	"claude-opus-5-6":   {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ThinkingCanDisable: new(false), ForcedToolChoice: new(false), ContextWindow: 1000000, MaxOutput: 128000},
	"claude-sonnet-5-6": {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ThinkingCanDisable: new(false), ForcedToolChoice: new(false), ContextWindow: 1000000, MaxOutput: 128000},

	"claude-opus-4.6":          {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000},
	"claude-opus-4.7":          {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000},
	"claude-opus-4-7":          {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000},
	"claude-opus-4.8":          {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000},
	"claude-opus-4-6":          {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000},
	"claude-opus-4-8":          {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000},
	"claude-opus-4.8-thinking": {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000},
	"claude-opus-4-8-thinking": {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000},
	"claude-sonnet-4.6":        {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000},
	"claude-sonnet-4-6":        {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000},
	// Sonnet 5.5 on Antigravity (upstream v0.5.99, a07ed95b): the bare id
	// already had a row, but only the base spelling — the four effort
	// variants fell through to the *claude*sonnet* pattern and lost the 1M
	// window. Extended in place rather than duplicated.
	//
	// thinkingOffType:"between_tools" — these models only end a thinking
	// block between tool calls; a turn that closes thinking at the end of the
	// turn gets a 400 from Anthropic on the thinking block shape.
	// forcedToolChoice:false — the models reject forced tool_choice pinning
	// ("any"/a named tool); the Claude request builder downgrades it.
	"claude-sonnet-5-5":                {Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ThinkingOffType: "between_tools", ForcedToolChoice: new(false), ContextWindow: 1000000, MaxOutput: 128000},
	"claude-sonnet-5-5-thinking":       {Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ThinkingOffType: "between_tools", ForcedToolChoice: new(false), ContextWindow: 1000000, MaxOutput: 128000},
	"claude-sonnet-5-5-high":           {Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ThinkingOffType: "between_tools", ForcedToolChoice: new(false), ContextWindow: 1000000, MaxOutput: 128000},
	"claude-sonnet-5-5-medium":         {Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ThinkingOffType: "between_tools", ForcedToolChoice: new(false), ContextWindow: 1000000, MaxOutput: 128000},
	"claude-sonnet-5-5-low":            {Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ThinkingOffType: "between_tools", ForcedToolChoice: new(false), ContextWindow: 1000000, MaxOutput: 128000},
	"claude-sonnet-5-5-max":            {Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ThinkingOffType: "between_tools", ForcedToolChoice: new(false), ContextWindow: 1000000, MaxOutput: 128000},
	"gemini-4-neon":                    {Vision: true, PDF: true, AudioInput: true, VideoInput: true, Reasoning: true, Search: true, Tools: true, ContextWindow: 1000000, MaxOutput: 65536},
	"gemini-4-neon-high":               {Vision: true, PDF: true, AudioInput: true, VideoInput: true, Reasoning: true, Search: true, Tools: true, ContextWindow: 1000000, MaxOutput: 65536},
	"gemini-4-neon-xhigh":              {Vision: true, PDF: true, AudioInput: true, VideoInput: true, Reasoning: true, Search: true, Tools: true, ContextWindow: 1000000, MaxOutput: 65536},
	"gemini-4-neon-medium":             {Vision: true, PDF: true, AudioInput: true, VideoInput: true, Reasoning: true, Search: true, Tools: true, ContextWindow: 1000000, MaxOutput: 65536},
	"gemini-4-neon-low":                {Vision: true, PDF: true, AudioInput: true, VideoInput: true, Reasoning: true, Search: true, Tools: true, ContextWindow: 1000000, MaxOutput: 65536},
	"claude-sonnet-5":                  {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000},
	"claude-sonnet-5-thinking":         {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000},
	"claude-sonnet-5-agentic":          {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000},
	"claude-sonnet-5-thinking-agentic": {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000},
	// MODEL_CAPABILITIES declares tools:false for this image model
	// (open-sse/providers/capabilities.js): an image endpoint takes no
	// function declarations. ToolsDeclared carries that verdict through the
	// merge, which would otherwise OR in the default's Tools:true.
	"gpt-image-1": {ImageOutput: true, ToolsDeclared: explicitBool(false)},
	// Agnes AI (apihub.agnes-ai.com). Both ids take text AND image URLs, so
	// without these rows every Agnes request resolved through
	// DefaultCapabilities (vision:false) and the image blocks were stripped
	// before dispatch, with no error. Limits are the vendor's per-model doc
	// pages (agnes-30-pro / agnes-30-flash).
	//
	// The 2.5 line gets no row on purpose: no vendor figures are published for
	// it, so those ids keep the default instead of inheriting 3.0's numbers,
	// and no `agnes*` glob is added — a pattern would also capture any future
	// id this provider ships (see the pattern-ownership rule).
	"agnes-3.0-pro":   {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 512000, MaxOutput: 65536},
	"agnes-3.0-flash": {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 512000, MaxOutput: 65536},
	// GLM-5.3-FLASH is the multimodal z.ai line and it carries the full 1M
	// window. Upstream decolua/9router#4656: z.ai's docs state that "GLM-5.3
	// and GLM-5.3-FLASH no longer support disabling thinking (an error will
	// occur if the thinking.type parameter is set to disabled)". Left unset,
	// CanDisableThinking reports true and the translator emits
	// enable_thinking:false on any turn that asked for no reasoning — z.ai
	// answers 400 code 1210 "Invalid API parameter". It looked intermittent
	// because only some turns ask.

	"glm-5.3-flash": {Vision: true, VideoInput: true, PDF: true, Reasoning: true, Tools: true, ThinkingFormat: "zai", ThinkingCanDisable: new(false), ContextWindow: 1000000, MaxOutput: 131072},
	// claude-fable-5 (no -1 suffix) is adaptive-only like fable-5-1; upstream
	// capabilities.js only matches it through *claude*fable* -> claude-budget,
	// which produced thinking{type:"enabled"} and a 400 on the real API.
	"claude-fable-5":   {Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000},
	"claude-fable-5-1": {Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ThinkingCanDisable: new(false), ContextWindow: 1000000, MaxOutput: 128000},
	"claude-fable-5-2": {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ThinkingCanDisable: new(false), ContextWindow: 1000000, MaxOutput: 128000},
	"glm-5.2":          {Reasoning: true, Tools: true, ThinkingFormat: "zai", ThinkingEffortSupported: true, ThinkingCanDisable: new(false), ContextWindow: 1000000, MaxOutput: 131072},
	// Upstream b6a9ca43: the exact glm-5.2 entry shadows the *glm-5.2*
	// pattern completely, so it must repeat the pattern's
	// ThinkingEffortSupported or reasoning_effort is dropped for GLM-5.2
	// (supported from 5.2 onward).
	// OpenCode serves the same weights under this free id from its own
	// inference service, which validates the body strictly: the zai thinking
	// object the *glm-5.3* pattern emits answers 400 unknown field
	// "thinking" while reasoning_effort is accepted (upstream 32c5f30a,
	// probed live on /inference/v1 and /zen/v1). Global like upstream: no
	// other provider serves this id.
	"glm-5.3-flash-free":           {Vision: true, VideoInput: true, PDF: true, Reasoning: true, ThinkingFormat: "openai", ThinkingCanDisable: new(false), ContextWindow: 1000000, MaxOutput: 128000},
	"glm-4.6v":                     {Vision: true, VideoInput: true, Reasoning: true, Tools: true, ThinkingFormat: "zai", ContextWindow: 128000, MaxOutput: 32768},
	"glm-4.5v":                     {Vision: true, VideoInput: true, Reasoning: true, Tools: true, ThinkingFormat: "zai", ContextWindow: 64000, MaxOutput: 16384},
	"deepseek-v4-flash-vision-exp": {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "deepseek", ContextWindow: 1000000, MaxOutput: 384000},
	"sensenova-6.8-flash":          {Vision: true, Reasoning: true, ThinkingFormat: "openai", ContextWindow: 1000000, MaxOutput: 131072},
	"sensenova-6.8-flash-lite":     {Vision: true, Reasoning: true, ThinkingFormat: "openai", ContextWindow: 1000000, MaxOutput: 131072},
	"deepseek-v4-vision":           {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "deepseek", ThinkingEffortSupported: true},
	"deepseek-v4.1-flash":          {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "deepseek", ContextWindow: 1000000, MaxOutput: 384000},
	// Some gateways publish this model under the hyphenated id (dash instead
	// of dot); without the row it fell through to the text-only `*deepseek-v4*`
	// pattern and lost its vision and 1M window.
	"deepseek-v4-1-flash": {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "deepseek", ContextWindow: 1000000, MaxOutput: 384000},
	"deepseek-flash":      {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "deepseek", ContextWindow: 128000, MaxOutput: 64000},
	// Muse Spark contributor ids carry the same 1M window as their -free
	// siblings (models.dev meta/muse-spark-1.x-contributor); without it the
	// muse lane fell to the 128k floor.
	"muse-spark-1.2-contributor":      {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ThinkingCanDisable: new(false), ContextWindow: 1048576, MaxOutput: 131072},
	"muse-spark-1.3-contributor":      {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ThinkingCanDisable: new(false), ContextWindow: 1048576, MaxOutput: 131072},
	"muse-spark-1.2-contributor-free": {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ThinkingCanDisable: new(false), ContextWindow: 1048576, MaxOutput: 131072},
	"muse-spark-1.3-contributor-free": {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ThinkingCanDisable: new(false), ForcedToolChoice: new(false), ContextWindow: 1048576, MaxOutput: 131072},
	"muse-spark-1.3":                  {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ThinkingCanDisable: new(false), ForcedToolChoice: new(false), ContextWindow: 1048576, MaxOutput: 131072},
	// Muse Ember / Wonder carry the same 1M context as Muse Spark; limits
	// are the OpenCode feeds' own (zen/v1/models and zen/go/v1/models
	// limit.context/output, probed live 2026-12-10). Without a row they
	// fell to the 128000/4096 floor while being routed to 1M models.
	"muse-ember-1.1-free": {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ThinkingCanDisable: new(false), ContextWindow: 1048576, MaxOutput: 270000},
	"muse-ember-1.0":      {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ThinkingCanDisable: new(false), ContextWindow: 1048576, MaxOutput: 270000},
	"muse-wonder-1.0":     {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ThinkingCanDisable: new(false), ContextWindow: 1048576, MaxOutput: 131072},
	// OpenCode Free Union Alpha — multimodal, 262K context, 131K output.
	"union-alpha": {Vision: true, Tools: true, ContextWindow: 262144, MaxOutput: 131072},
	// OpenCode Free ids newer than the tables above (upstream #2690): without
	// a row they fall through to text-only defaults and the client's
	// reasoning_effort is stripped before it reaches the upstream. Modality
	// and limit values are taken verbatim from upstream (models.dev).
	"space-bunny-free":            {Vision: true, VideoInput: true, Reasoning: true, ThinkingFormat: "openai", ContextWindow: 1048576, MaxOutput: 524288},
	"space-bunny":                 {Vision: true, VideoInput: true, Reasoning: true, ThinkingFormat: "openai", ContextWindow: 1048576, MaxOutput: 524288},
	"big-pickle":                  {Reasoning: true, ThinkingFormat: "openai", ContextWindow: 200000, MaxOutput: 32000},
	"exo-free":                    {Vision: true, Reasoning: true, ThinkingFormat: "openai", ContextWindow: 1048576, MaxOutput: 131072},
	"fledge-alpha-free":           {Vision: true, Reasoning: true, ThinkingFormat: "openai", ContextWindow: 1048576, MaxOutput: 131072},
	"longcat-2.0":                 {Reasoning: true, ThinkingFormat: "openai", ContextWindow: 1000000, MaxOutput: 131072},
	"longcat-2.0-free":            {Reasoning: true, ThinkingFormat: "openai", ContextWindow: 1000000, MaxOutput: 131072},
	"longcat-2.5-preview-free":    {Vision: true, Reasoning: true, ThinkingFormat: "openai", ContextWindow: 1000000, MaxOutput: 131072},
	"north-mini-code-free":        {Reasoning: true, ThinkingFormat: "openai", ContextWindow: 256000, MaxOutput: 64000},
	"ring-2.6-1t-free":            {Reasoning: true, ThinkingFormat: "openai", ContextWindow: 262000, MaxOutput: 66000},
	"x-preview-f-free":            {Vision: true, VideoInput: true, Reasoning: true, ThinkingFormat: "openai", ContextWindow: 1000000, MaxOutput: 131072},
	"iceman-free":                 {Reasoning: true, ThinkingFormat: "openai", ContextWindow: 262144, MaxOutput: 131072},
	"beam-free":                   {ContextWindow: 1048576, MaxOutput: 131072},
	"flint-40b-free":              {Reasoning: true, ThinkingFormat: "openai", ContextWindow: 262144, MaxOutput: 65536},
	"nemotron-3.5-super-vl-free":  {Reasoning: true, ThinkingFormat: "openai", ContextWindow: 1048576, MaxOutput: 131072},
	"jev-1.13-free":               {ContextWindow: 64000, MaxOutput: 32000},
	"nemotron-3.5-lightning-free": {ContextWindow: 262144, MaxOutput: 262144},
	"hy4-flash-free":              {Reasoning: true, ThinkingFormat: "openai", ContextWindow: 1048576, MaxOutput: 65536},
	"vision-model":                {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "qwen", ContextWindow: 1000000},
	"coder-model":                 {Reasoning: true, Tools: true, ThinkingFormat: "qwen", ContextWindow: 1000000},
	"kimi-k3":                     {Vision: true, VideoInput: true, Reasoning: true, Tools: true, ThinkingFormat: "kimi", ThinkingCanDisable: new(false), ContextWindow: 1048576, MaxOutput: 131072},
	"k3":                          {Vision: true, VideoInput: true, Reasoning: true, Tools: true, ThinkingFormat: "kimi", ThinkingCanDisable: new(false), ContextWindow: 1048576, MaxOutput: 131072},
	"kimi-k3.1-pro":               {Vision: true, VideoInput: true, Reasoning: true, Tools: true, ThinkingFormat: "kimi", ThinkingCanDisable: new(false), ContextWindow: 1048576, MaxOutput: 131072},
	"k3.1-pro":                    {Vision: true, VideoInput: true, Reasoning: true, Tools: true, ThinkingFormat: "kimi", ThinkingCanDisable: new(false), ContextWindow: 1048576, MaxOutput: 131072},
	"k3.2-flash":                  {Vision: true, VideoInput: true, Reasoning: true, Tools: true, ThinkingFormat: "kimi", ThinkingCanDisable: new(false), ContextWindow: 1048576},
	"k3.1-pro-highspeed":          {Vision: true, VideoInput: true, Reasoning: true, Tools: true, ThinkingFormat: "kimi", ThinkingCanDisable: new(false), ContextWindow: 1048576, MaxOutput: 131072},
	"kimi-for-coding":             {Vision: true, VideoInput: true, Reasoning: true, Tools: true, ThinkingFormat: "kimi", ThinkingCanDisable: new(false), ContextWindow: 262144, MaxOutput: 65536},
	"kimi-for-coding-highspeed":   {Vision: true, VideoInput: true, Reasoning: true, Tools: true, ThinkingFormat: "kimi", ThinkingCanDisable: new(false), ContextWindow: 262144, MaxOutput: 65536},
	"kimi-k2.7-code":              {Vision: true, VideoInput: true, Reasoning: true, Tools: true, ThinkingFormat: "kimi", ThinkingCanDisable: new(false), ContextWindow: 262144, MaxOutput: 65536},
	"kimi-k2.7-code-highspeed":    {Vision: true, VideoInput: true, Reasoning: true, Tools: true, ThinkingFormat: "kimi", ThinkingCanDisable: new(false), ContextWindow: 262144, MaxOutput: 65536},
}

// codexExtendedContextWindow is the context window the codex registry
// publishes for the `[1m]` extended-context variants. The suffix is a 9router
// catalog id, not a wire id — upstream resolves it to the base model through
// `upstreamModelId` — so these entries carry their own window rather than
// inheriting the base model's.
const codexExtendedContextWindow = 872000

func codexGpt56Caps(contextWindow int) Capabilities {
	return Capabilities{
		Vision: true, Reasoning: true, Search: true, Tools: true,
		ThinkingFormat: "openai", ContextWindow: contextWindow, MaxOutput: 128000,
	}
}

// devinCLIGPTCaps is Devin CLI's own GPT declaration (upstream
// DEVIN_CLI_GPT_CAPS): a 200k window even though the models are GPT-5.4/5.5.
var devinCLIGPTCaps = Capabilities{
	Vision: true, Reasoning: true, Search: true, Tools: true,
	ThinkingFormat: "openai", ContextWindow: 200000, MaxOutput: 128000,
}

var qoderCapabilities = map[string]Capabilities{
	// Tier aliases resolve to a variable target upstream; keep them text-only
	// and on the default window rather than guessing.
	"auto":      {ContextWindow: 200000, MaxOutput: 32768},
	"efficient": {ContextWindow: 200000, MaxOutput: 32768},
	"lite":      {ContextWindow: 200000, MaxOutput: 32768},
	// Concrete ids read images back, so they are vision-capable.
	"ultimate":      {Vision: true, Reasoning: true, ContextWindow: 200000, MaxOutput: 65536},
	"performance":   {Vision: true, ContextWindow: 200000, MaxOutput: 65536},
	"qmodel_38max":  {Vision: true, Reasoning: true, ContextWindow: 200000, MaxOutput: 65536},
	"qmodel_latest": {Vision: true, ContextWindow: 200000, MaxOutput: 65536},
	"qmodel":        {Vision: true, ContextWindow: 200000, MaxOutput: 65536},
	"qfmodel":       {Vision: true, Reasoning: true, ContextWindow: 200000, MaxOutput: 65536},
	"kmodel_latest": {Vision: true, ContextWindow: 200000, MaxOutput: 65536},
	"kmodel":        {Vision: true, ContextWindow: 200000, MaxOutput: 65536},
	"gmodel":        {Vision: true, Reasoning: true, ContextWindow: 200000, MaxOutput: 65536},
	"gfmodel":       {Vision: true, Reasoning: true, ContextWindow: 200000, MaxOutput: 65536},
	"dmodel":        {Vision: true, Reasoning: true, ContextWindow: 200000, MaxOutput: 65536},
	"dfmodel":       {Vision: true, Reasoning: true, ContextWindow: 200000, MaxOutput: 65536},
	"mmodel":        {Vision: true, ContextWindow: 200000, MaxOutput: 65536},
	// Frontier reasoning pair; absent from many per-account catalogs, so they
	// are routed through a static model_config.
	"smodel": {Vision: true, Reasoning: true, ContextWindow: 180000, MaxOutput: 65536},
	"cmodel": {Vision: true, Reasoning: true, ContextWindow: 180000, MaxOutput: 65536},
}

var providerCapabilities = map[string]map[string]Capabilities{
	"qoder": qoderCapabilities,
	// Qoder CN serves the identical model catalog from the CN gateway, so it
	// shares the intl Qoder capability table verbatim.
	"qoder-cn": qoderCapabilities,
	// Qoder Teams serves the same model catalog from the CN gateway, so it
	// shares the Qoder capability table verbatim.
	"qoder-team": qoderCapabilities,
	// OpenCode Free (oc): the free lane's MiMo route is OpenRouter-backed and
	// takes the plain OpenAI reasoning_effort enum verbatim ("none" really
	// drops thinking). The global *mimo*v2.6* pattern describes Xiaomi's own
	// API (DeepSeek-shaped thinking object, always on), which this lane
	// ignores: thinking.type:disabled still streamed reasoning. Limits repeat
	// the family pattern deliberately: the synced catalog carries no opencode
	// limit delta for this id, so 1M/131k is what the lane already published.
	// opencode-acp serves the OpenCode CLI's own free roster over ACP. The
	// windows come from models.dev's per-gateway `opencode` entry and the
	// zen feed's limit.context/limit.output, probed live 2026-12-10; the two
	// agree. The lane row short-circuits the global exact rows for the same
	// ids, so each row restates the modality/thinking flags those rows
	// declare (upstream #2690 and the sibling opencode table) — without them
	// every id on this lane advertised non-reasoning and the client's
	// reasoning_effort was stripped before it reached the upstream
	// (caps_tables_test pins the flags; the thinking_levels.json fixture pins
	// the level sets).
	//
	// The free lane's window for the same ids is smaller than the pattern
	// table's guess for some of them (big-pickle is 200k, not 1M), so the
	// rows are per id rather than inherited.
	"opencode-acp": {
		"big-pickle":                  {Reasoning: true, ThinkingFormat: "openai", Tools: true, ContextWindow: 200000, MaxOutput: 32000},
		"deepseek-v4.1-flash-free":    {Vision: true, Reasoning: true, ThinkingFormat: "deepseek", Tools: true, ContextWindow: 200000, MaxOutput: 32000},
		"flint-v1.1-free":             {Tools: true, ContextWindow: 262144, MaxOutput: 262144},
		"hy4-flash-free":              {Reasoning: true, ThinkingFormat: "openai", Tools: true, ContextWindow: 1048576, MaxOutput: 65536},
		"iceman-free":                 {Reasoning: true, ThinkingFormat: "openai", Tools: true, ContextWindow: 262144, MaxOutput: 131072},
		"mimo-v2.6-flash-free":        {Vision: true, AudioInput: true, VideoInput: true, Reasoning: true, ThinkingFormat: "openai", ThinkingCanDisable: new(true), Tools: true, ContextWindow: 200000, MaxOutput: 32000},
		"muse-ember-1.1-free":         {Vision: true, Reasoning: true, ThinkingFormat: "openai", ThinkingCanDisable: new(false), Tools: true, ContextWindow: 1048576, MaxOutput: 270000},
		"nemotron-3.5-lightning-free": {Reasoning: true, ThinkingFormat: "openai", Tools: true, ContextWindow: 262144, MaxOutput: 262144},
		"nemotron-3.5-super-vl-free":  {Reasoning: true, ThinkingFormat: "openai", Tools: true, ContextWindow: 1048576, MaxOutput: 131072},
		"seaglass-alpha-free":         {Tools: true, ContextWindow: 1048576, MaxOutput: 131072},
		"subq-savant-1.4-free":        {Tools: true, ContextWindow: 4194304, MaxOutput: 4194304},
		"tidepool-alpha-free":         {Tools: true, ContextWindow: 1048576, MaxOutput: 131072},
	},
	"opencode": {
		"mimo-v2.6-flash-free": {Vision: true, AudioInput: true, VideoInput: true, Reasoning: true, ThinkingFormat: "openai", ThinkingCanDisable: new(true), ContextWindow: 1048576, MaxOutput: 131072},
		// The free lane's deepseek-v4.1-flash rejects prompts above ~330k tokens
		// (upstream #5097); pin the published window so clients compact instead
		// of hard-failing mid-session.
		"deepseek-v4.1-flash-free": {Vision: true, Reasoning: true, ThinkingFormat: "deepseek", ContextWindow: 330000, MaxOutput: 128000},
		// Free ids the family patterns mis-guess: models.dev's opencode entry
		// is the per-gateway source (the free lane truncates differently from
		// the vendor API). Without these rows ling/nemotron fell to the
		// *ling-*/*nemotron* 128k floor.
		"ling-3.0-flash-fin-free":     {Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 262144, MaxOutput: 32768},
		"nemotron-3-ultra-free":       {Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 1000000, MaxOutput: 128000},
		"nemotron-3.5-lightning-free": {Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 262144, MaxOutput: 262144},
		// hy4 free ids: the provider's own zen feed (limit.context/output,
		// probed live) and models.dev's opencode entry both file 1M/65536.
		// Without a row hy4-flash-free fell to the 128k floor (no *hy4*
		// pattern exists). Window pinned only; thinking stays on the family
		// resolution (the fixture pins it).
		"hy4-flash-free":             {Tools: true, ContextWindow: 1048576, MaxOutput: 65536},
		"iceman-free":                {ContextWindow: 262144, MaxOutput: 131072},
		"beam-free":                  {ContextWindow: 1048576, MaxOutput: 131072},
		"flint-40b-free":             {ContextWindow: 262144, MaxOutput: 65536},
		"tinsel-alpha-free":          {ForcedToolChoice: new(false)},
		"nemotron-3.5-super-vl-free": {ContextWindow: 1048576, MaxOutput: 131072},
		"jev-1.13-free":              {ContextWindow: 64000, MaxOutput: 32000},
	},
	"nvidia": {
		"nvidia/nemotron-3.5-bolt-e4b":                  {Tools: true, ContextWindow: 128000, MaxOutput: 8192},
		"nvidia/nemotron-3.5-lightning-30b-a3b":         {Reasoning: true, ThinkingFormat: "openai", ContextWindow: 128000, MaxOutput: 8192},
		"nvidia/nemotron-3-nano-omni-30b-a3b-reasoning": {Reasoning: true, ThinkingFormat: "openai", ContextWindow: 128000, MaxOutput: 8192},
		"nvidia/nemotron-3-ultra-550b-a55b":             {Tools: true, Reasoning: true, ThinkingFormat: "openai", ContextWindow: 1000000, MaxOutput: 8192},
		"poolside/laguna-xs-2.1":                        {Tools: true, ContextWindow: 200000, MaxOutput: 32000},
		"meta/llama-guard-4-12b":                        {ContextWindow: 128000, MaxOutput: 4096},
		"nvidia/riva-translate-4b-instruct-v2":          {ContextWindow: 128000, MaxOutput: 4096},
		"meta/llama-3.3-70b-instruct":                   {Tools: true, ContextWindow: 128000, MaxOutput: 4096},
		"minimaxai/minimax-m2.7":                        {Reasoning: true, ThinkingFormat: "openai", ThinkingCanDisable: new(false), ContextWindow: 200000, MaxOutput: 131072},
		// NIM 422s ("input rejected by content safety screening") on MiniMax's
		// native `thinking` object; without this entry the global *minimax*
		// pattern sends it. Upstream decolua/9router a7cbf256.
		"minimaxai/minimax-m3.1-flash": {Vision: true, Tools: true, Reasoning: true, ThinkingFormat: "openai", ThinkingCanDisable: new(false), ContextWindow: 262144, MaxOutput: 131072},
		"minimaxai/minimax-m3":         {Vision: true, Reasoning: true, ThinkingFormat: "openai", ThinkingCanDisable: new(false), ContextWindow: 512000, MaxOutput: 131072},
		// upstream decolua/9router#4544 (merged 0f7f6e72): NIM serves
		// z-ai/glm-5.2 with a 1M window, matching the *glm-5.2* pattern the
		// sibling lanes resolve.
		"z-ai/glm-5.2":                  {Reasoning: true, ThinkingFormat: "openai", ContextWindow: 1000000, MaxOutput: 128000},
		"deepseek-ai/deepseek-v4-pro":   {Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 1000000, MaxOutput: 65536},
		"deepseek-ai/deepseek-v4-flash": {Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 1000000, MaxOutput: 65536},
		// Free-tier ids the family patterns mis-guess: gemma-4 carries a 256k
		// window on NIM (models.dev), gpt-oss-120b matches the sibling 20b's
		// 131072/131072 declaration.
		"google/gemma-4-31b-it": {Vision: true, Reasoning: true, Tools: true, ContextWindow: 256000, MaxOutput: 16384},
		"openai/gpt-oss-120b":   {Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 131072, MaxOutput: 131072},
	},
	"codex": {
		// Codex OAuth reports its own context windows (open-sse/providers/
		// capabilities.js), which differ from both the OpenAI API's and the
		// sibling GPT-5.6 models' — Sol is wider than Terra/Luna, and the [1m]
		// variants are wider again.
		"gpt-6-astra":   codexGpt56Caps(272000),
		"gpt-6-sol":     codexGpt56Caps(272000),
		"gpt-6-luna":    codexGpt56Caps(272000),
		"gpt-6.1-sol":   codexGpt56Caps(272000),
		"gpt-6.2-astra": codexGpt56Caps(272000),
		"gpt-6.3-astra": codexGpt56Caps(272000),
		"gpt-6.2-sol":   codexGpt56Caps(272000),
		// codex-rs/models-manager/models.json: gpt-6.1-terra carries a 500k
		// window on Codex (the API model is 1.05M; Codex caps the default
		// window like its siblings).
		"gpt-6.1-terra":          codexGpt56Caps(500000),
		"gpt-6-astra[1m]":        codexGpt56Caps(codexExtendedContextWindow),
		"gpt-6-sol[1m]":          codexGpt56Caps(codexExtendedContextWindow),
		"gpt-6.2-astra[1m]":      codexGpt56Caps(codexExtendedContextWindow),
		"gpt-6.3-astra[1m]":      codexGpt56Caps(codexExtendedContextWindow),
		"gpt-6.2-sol[1m]":        codexGpt56Caps(codexExtendedContextWindow),
		"gpt-6-luna[1m]":         codexGpt56Caps(codexExtendedContextWindow),
		"gpt-5.6-sol":            codexGpt56Caps(372000),
		"gpt-5.6-sol[1m]":        codexGpt56Caps(codexExtendedContextWindow),
		"gpt-5.6-sol-review":     codexGpt56Caps(372000),
		"gpt-5.6-terra":          codexGpt56Caps(272000),
		"gpt-5.6-terra[1m]":      codexGpt56Caps(codexExtendedContextWindow),
		"gpt-5.6-terra-review":   codexGpt56Caps(272000),
		"gpt-5.6-luna":           codexGpt56Caps(272000),
		"gpt-5.6-luna[1m]":       codexGpt56Caps(codexExtendedContextWindow),
		"gpt-5.6-luna-review":    codexGpt56Caps(272000),
		"gpt-5.6-sol-image":      {ImageOutput: true, Tools: true},
		"gpt-5.6-terra-image":    {ImageOutput: true, Tools: true},
		"gpt-5.6-luna-image":     {ImageOutput: true, Tools: true},
		"gpt-image-2.5":          {ImageOutput: true, Tools: true},
		"gpt-image-2.5-flare":    {ImageOutput: true, Tools: true},
		"gpt-image-2.5-sunburst": {ImageOutput: true, Tools: true},
		"gpt-image-2.6-flare":    {ImageOutput: true, Tools: true},
		"gpt-image-2.6-sunburst": {ImageOutput: true, Tools: true},
		"gpt-image-2":            {ImageOutput: true, Tools: true},
		"gpt-image-1.5":          {ImageOutput: true, Tools: true},
	},
	// ChatGPT (plan) — the same OpenAI model family as the codex table above,
	// reached through the public Responses API on the plan quota. The windows
	// are the Codex-verified ones for the shared ids (OpenAI's own
	// measurements for this family); the [1m] codex variants do not exist on
	// the plan lane, so the plan table carries only base ids.
	"chatgpt": {
		"gpt-6.3-astra": codexGpt56Caps(272000),
		"gpt-6.2-sol":   codexGpt56Caps(272000),
		"gpt-6.2-astra": codexGpt56Caps(272000),
		"gpt-6.1-sol":   codexGpt56Caps(272000),
		"gpt-6.1-terra": codexGpt56Caps(500000),
		"gpt-6-sol":     codexGpt56Caps(272000),
		"gpt-6-astra":   codexGpt56Caps(272000),
		"gpt-6-luna":    codexGpt56Caps(272000),
		"gpt-5.6-sol":   codexGpt56Caps(372000),
		"gpt-5.6-terra": codexGpt56Caps(272000),
		"gpt-5.6-luna":  codexGpt56Caps(272000),
	},
	// Catalog mirrors the codebuddy.cn product-config payload, snapshot
	// 2026-09-30 (upstream #4614). ContextWindow AND MaxOutput are both
	// declared on purpose: GetCapabilitiesDetailForModel only consults the
	// models.dev catalog while both are zero, so setting one alone would
	// silently disable the catalog lookup for these ids.
	"codebuddy-cn": {
		"glm-5.2":       {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ThinkingCanDisable: new(true), ContextWindow: 1000000, MaxOutput: 131072},
		"glm-5.1":       {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ThinkingCanDisable: new(false), ContextWindow: 200000, MaxOutput: 48000},
		"glm-5.0-turbo": {Reasoning: true, Tools: true},
		"minimax-m3":    {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ThinkingCanDisable: new(false), ContextWindow: 512000, MaxOutput: 524288},
		"minimax-m2.7":  {Reasoning: true, Tools: true},
		"kimi-k2.5":     {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ThinkingCanDisable: new(false), ContextWindow: 164000, MaxOutput: 32000},
		// Upstream #4614 drops glm-5v-turbo / kimi-k2.7 / kimi-k2.6 from the
		// published server list, and v0.5.99 keeps them dropped. They stay here
		// on purpose: a saved combo or connection naming one of them is still
		// routable here, and dropping the row would make a shipped model
		// unroutable for no user-visible gain. The level divergence this
		// causes is recorded in thinking_levels_fixture_test.go. The limits
		// are the server's own figures.
		"glm-5v-turbo":  {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ThinkingCanDisable: new(false), ContextWindow: 200000, MaxOutput: 64000},
		"kimi-k2.7":     {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ThinkingCanDisable: new(false), ContextWindow: 256000, MaxOutput: 32000},
		"kimi-k2.6":     {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ThinkingCanDisable: new(false), ContextWindow: 256000, MaxOutput: 32000},
		"hy3-preview":   {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ThinkingCanDisable: new(false), ContextWindow: 192000, MaxOutput: 64000},
		"hy3":           {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ThinkingCanDisable: new(false), ContextWindow: 192000, MaxOutput: 64000},
		"hy3-x":         {Vision: true, Reasoning: true, Tools: true},
		"hy4-preview":   {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ThinkingCanDisable: new(false), ContextWindow: 1000000, MaxOutput: 64000},
		"hy4-preview-x": {Vision: true, Reasoning: true, Tools: true},
		"glm-5.3":       {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ThinkingCanDisable: new(true), ContextWindow: 1000000, MaxOutput: 131072},
		"glm-5.3-flash": {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ThinkingCanDisable: new(true), ContextWindow: 1000000, MaxOutput: 131072},
		"kimi-k3-1":     {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ThinkingCanDisable: new(false), ContextWindow: 1000000, MaxOutput: 1048576},
		// contextWindow is the server's contextWindow.defaultLength (300000),
		// NOT maxInputTokens: k2.8 publishes supportedLengths [300000, 1000000]
		// and the gateway only serves 1M to callers who opt in, which this
		// executor never does. Budgeting 1M here would let the capacity
		// adapter plan against a window the model does not actually have.
		"kimi-k2.8-preview":   {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ThinkingCanDisable: new(true), ContextWindow: 300000, MaxOutput: 131072},
		"deepseek-v4-pro":     {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ThinkingCanDisable: new(true), ContextWindow: 1000000, MaxOutput: 393216},
		"deepseek-v4.1-flash": {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ThinkingCanDisable: new(true), ContextWindow: 1000000, MaxOutput: 393216},
		"deepseek-v4-flash":   {Reasoning: true, Tools: true, ThinkingFormat: "openai", ThinkingCanDisable: new(false), ContextWindow: 1000000, MaxOutput: 50000},
		"deepseek-v3-2-volc":  {Reasoning: true, Tools: true, ThinkingFormat: "openai", ThinkingCanDisable: new(false), ContextWindow: 96000, MaxOutput: 32000},
	},
	"hcnsec": {
		"auto":                     {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai"},
		"DeepSeek-V4-Flash":        {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 1000000, MaxOutput: 384000},
		"DeepSeek-V4-Pro":          {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 1000000, MaxOutput: 384000},
		"DeepSeek-V4.1-Flash":      {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 1000000, MaxOutput: 128000},
		"glm-5.3":                  {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 1000000, MaxOutput: 131072},
		"glm-5.3-flash":            {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 1000000, MaxOutput: 131072},
		"MiMo-V2.6-Flash":          {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 1048576, MaxOutput: 131072},
		"MiniCPM-V-4.7-35B-A3B":    {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 262144, MaxOutput: 65536},
		"MiniMax-M3.1-Flash":       {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 1000000, MaxOutput: 131072},
		"Qwen3-Embedding-8B":       {},
		"Qwen3.8-27B":              {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 200000, MaxOutput: 65536},
		"Qwen3.8-Flash-Next":       {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 262144, MaxOutput: 65536},
		"sensenova-6.8-flash":      {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 1000000, MaxOutput: 131072},
		"sensenova-6.8-flash-lite": {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 1000000, MaxOutput: 131072},
		"sensenova-u1.5-lite":      {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai"},
		"step-5-preview":           {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 1000000, MaxOutput: 64000},
		"stepaudio-2.5-asr":        {},
		"stepaudio-2.5-chat":       {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai"},
		"stepaudio-2.5-realtime":   {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai"},
		"stepaudio-2.5-tts":        {},
	},
	"poolside": {
		"laguna-s-2.1":  {Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 1000000, MaxOutput: 32000},
		"laguna-xs-2.1": {Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 200000, MaxOutput: 32000},
	},
	// sensenova-intl serves the same OpenAI wire as the China lane; the 6.8 pair
	// mirrors the sensenova rows above and u1.5-lite is the image-gen id served
	// through the image lane (upstream registry/sensenova-intl.js, 14b27dc7).
	"sensenova-intl": {
		"sensenova-6.8-flash":      {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 262144, MaxOutput: 65536},
		"sensenova-6.8-flash-lite": {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 262144, MaxOutput: 65536},
		"sensenova-6.7-flash-lite": {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 262144, MaxOutput: 65536},
		"sensenova-u1.5-lite":      {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai"},
	},
	// Devin CLI's registry declares 200k for these GPT variants; the generic
	// gpt-5.4/5.5 rows now publish the 1.05M API window, so the gateway's own
	// number has to be recorded here (upstream decolua/9router 89ffac5a).
	"devin-cli": {
		"gpt-5.4-high":   devinCLIGPTCaps,
		"gpt-5.4-medium": devinCLIGPTCaps,
		"gpt-5.4-low":    devinCLIGPTCaps,
		"gpt-5.5-xhigh":  devinCLIGPTCaps,
		"gpt-5.5-high":   devinCLIGPTCaps,
		"gpt-5.5-medium": devinCLIGPTCaps,
		"gpt-5.5-low":    devinCLIGPTCaps,
	},
	// agy-acp: models served by the local agy 1.5.9 CLI over ACP. The roster
	// is explicit (no cross-provider aliasing); context window is agy's own
	// 1M-token session window reported by session/new usage_update.
	// agy-acp: full Antigravity roster served by the local agy CLI over ACP.
	// Synced with internal/providers/registry_models.go. Context window is agy's
	// own 1M-token session window; models an account cannot select still list
	// here and fail with a clear error at session/new, not silently.
	"agy-acp": {
		"gemini-helium-xhigh":      {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-helium-high":       {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-helium-medium":     {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-helium-low":        {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-helium":            {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-4-carbon-high":     {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-4-carbon-medium":   {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-4-carbon-low":      {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-4-carbon":          {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-4-argon-high":      {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-4-argon-medium":    {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-4-argon-low":       {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-4-argon":           {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-4-hydrogen-xhigh":  {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-4-hydrogen-high":   {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-4-hydrogen-medium": {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-4-hydrogen-low":    {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-4-hydrogen":        {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-4-neon-xhigh":      {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-4-neon-high":       {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-4-neon-medium":     {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-4-neon-low":        {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-4-neon":            {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-3.8-flash-high":    {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-3.8-flash-medium":  {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-3.8-flash-low":     {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-3.8-flash":         {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-3.7-flash-high":    {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-3.7-flash-medium":  {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-3.7-flash-low":     {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-3.1-pro-high":      {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-pro-agent":         {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gemini-3.1-pro-low":       {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"claude-sonnet-5-5-high":   {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"claude-sonnet-5-5-medium": {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"claude-sonnet-5-5-low":    {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"claude-sonnet-5-5":        {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"claude-opus-5-5-high":     {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"claude-opus-5-5-medium":   {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"claude-opus-5-5-low":      {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"claude-opus-5-5":          {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"claude-sonnet-5-5-max":    {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"claude-opus-5-5-max":      {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"claude-sonnet-4-6":        {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"claude-opus-4-6-thinking": {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gpt-oss-120b-medium":      {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"gpt-oss-120b":             {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"claude-sonnet":            {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
		"claude-opus":              {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
	},
	// MiniMax direct API-key lane: M4 accepts output_config.effort like the
	// mcode lane while older MiniMax models still drop it upstream (7bf4dac6).
	"minimax": {
		"MiniMax-M4": {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "claude-adaptive", ThinkingCanDisable: new(false), ContextWindow: 1000000, MaxOutput: 262144},
	},
	// MiniMax Code (mcode) credits lane — Anthropic messages on the mavis
	// gateway, thinking as adaptive effort via output_config.effort
	// (claude-adaptive). Limits are the static catalog magpie's minimax plugin
	// ships; the M2.7 pair always thinks and takes no effort knob in MiniMax
	// Code itself, hence thinkingCanDisable:false. Port of upstream
	// decolua/9router open-sse/providers/capabilities.js.
	"minimax-code": {
		"MiniMax-M3.1-Flash-Preview": {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "claude-adaptive", ThinkingCanDisable: new(false), ContextWindow: 512000, MaxOutput: 128000},
		"MiniMax-M3":                 {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 512000, MaxOutput: 128000},
		"MiniMax-M2.7":               {Reasoning: true, Tools: true, ThinkingFormat: "claude-adaptive", ThinkingCanDisable: new(false), ContextWindow: 200000, MaxOutput: 128000},
		"MiniMax-M2.7-highspeed":     {Reasoning: true, Tools: true, ThinkingFormat: "claude-adaptive", ThinkingCanDisable: new(false), ContextWindow: 200000, MaxOutput: 128000},
	},
	// Zed's hosted Anthropic lane serves claude-haiku-5-5 with adaptive
	// thinking. The global *claude*haiku* pattern emits the budget shape
	// (thinking.type.enabled + budget_tokens), which Zed rejects with 400:
	// `"thinking.type.enabled" is not supported for this model. Use
	// "thinking.type.adaptive" and "output_config.effort"`. claude-adaptive
	// emits exactly that pair, so the id is pinned here for the zed lane only
	// — other lanes keep the budget shape for the same id. Port of upstream
	// decolua/9router open-sse/providers/capabilities.js, which pins the same
	// id for opencode-go; Zed routes this model through the same Anthropic
	// backend. Limits follow the model, not the pattern: the Zed catalogue
	// reports 1M context / 128k output, not the 200k/8192 the haiku substring
	// table guesses.
	"zed": {
		"claude-haiku-5-5": {Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000},
	},
	// GitHub Copilot routes Claude to its Anthropic-native /v1/messages shim,
	// which applies Anthropic's per-model thinking rules: claude-haiku-5.5 is
	// adaptive-only there too, and the budget shape the global *claude*haiku*
	// pattern sends comes back 400 "thinking.type.enabled" is not supported
	// (live probe). Limits are stated because this override short-circuits the
	// catalog overlay; they match the synced catalog's github entry. Port of
	// upstream decolua/9router open-sse/providers/capabilities.js (8aef7480).
	"github": {
		"claude-haiku-5.5": {Vision: true, PDF: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000},
	},
	// commandcode pins haiku-5-5 to the catalog values: the generic commandcode
	// fallback (200000/8192 for every claude-haiku id) understates the real
	// window — GET https://api.commandcode.ai/provider/v1/models reports
	// context_length 1000000 for this id (claude-haiku-4-5-20251001 stays 200000,
	// so the 1M is per-model, not gateway-wide) and maxOutput 128000. Thinking
	// stays the lane's commandcode format with effort. Port of upstream
	// decolua/9router open-sse/providers/capabilities.js (8aef7480).
	"commandcode": {
		"claude-haiku-5-5": {Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "commandcode", ThinkingEffortSupported: true, ContextWindow: 1000000, MaxOutput: 128000},
	},
	"alitp-intl": {
		"qwen4-35b-a3b":        {Vision: true, VideoInput: true, Reasoning: true, ThinkingFormat: "qwen", ContextWindow: 1000000, MaxOutput: 262144},
		"qwen4-max":            {Vision: true, VideoInput: true, Reasoning: true, ThinkingFormat: "qwen", ContextWindow: 1000000, MaxOutput: 393216},
		"qwen4-max-preview":    {Vision: true, VideoInput: true, Reasoning: true, ThinkingFormat: "qwen", ContextWindow: 1000000, MaxOutput: 393216},
		"qwen3.8-max":          {Vision: true, VideoInput: true, Reasoning: true, ThinkingFormat: "qwen", ContextWindow: 1000000, MaxOutput: 131072},
		"qwen3.8-flash":        {Vision: true, Reasoning: true, ThinkingFormat: "qwen", ContextWindow: 1000000, MaxOutput: 131072},
		"qwen3.7-max":          {Vision: false, Reasoning: true, ThinkingFormat: "qwen", ContextWindow: 1000000, MaxOutput: 131072},
		"qwen3.7-plus":         {Vision: true, Reasoning: true, ThinkingFormat: "qwen", ContextWindow: 1000000, MaxOutput: 131072},
		"deepseek-v4-pro-0813": {Reasoning: true, ThinkingFormat: "deepseek", ThinkingEffortSupported: true, ContextWindow: 1000000, MaxOutput: 393216},
	},
	"qwencloud": {
		"qwen4-35b-a3b":        {Vision: true, VideoInput: true, Reasoning: true, ThinkingFormat: "qwen", ContextWindow: 1000000, MaxOutput: 262144},
		"qwen4-max":            {Vision: true, VideoInput: true, Reasoning: true, ThinkingFormat: "qwen", ContextWindow: 1000000, MaxOutput: 393216},
		"qwen4-max-preview":    {Vision: true, VideoInput: true, Reasoning: true, ThinkingFormat: "qwen", ContextWindow: 1000000, MaxOutput: 393216},
		"qwen3.8-max":          {Vision: true, VideoInput: true, Reasoning: true, ThinkingFormat: "qwen", ContextWindow: 1000000, MaxOutput: 131072},
		"qwen3.8-flash":        {Vision: true, Reasoning: true, ThinkingFormat: "qwen", ContextWindow: 1000000, MaxOutput: 131072},
		"qwen3.7-max":          {Vision: false, Reasoning: true, ThinkingFormat: "qwen", ContextWindow: 1000000, MaxOutput: 131072},
		"qwen3.7-plus":         {Vision: true, Reasoning: true, ThinkingFormat: "qwen", ContextWindow: 1000000, MaxOutput: 131072},
		"deepseek-v4-pro-0813": {Reasoning: true, ThinkingFormat: "deepseek", ThinkingEffortSupported: true, ContextWindow: 1000000, MaxOutput: 393216},
	},
	"alims-intl": {
		"qwen4-35b-a3b": {Vision: true, VideoInput: true, Reasoning: true, ThinkingFormat: "qwen", ContextWindow: 1000000, MaxOutput: 262144},
	},
	// Kado (https://kado.so): one managed model, `kado`. The window is the
	// vendor's published 128K (kado.so docs), probed live 2026-12-27: vision
	// (image_url in, image_tokens accounted), reasoning_effort (reasoning_content
	// streamed back), tool calling and SSE streaming all answer on the plain
	// OpenAI lane. The feed at /v1/models carries no context_length, so this
	// row is the static fallback the gateway publishes; the 16384 default stays
	// an output budget, not a window claim.
	"kado": {
		"kado": {Vision: true, Reasoning: true, ThinkingFormat: "openai", Tools: true, ContextWindow: 128000, MaxOutput: 16384},
	},
	"autoclaw": {
		// Verified against the installed AutoClaw 2.6.1 model catalog
		// snapshot: every model has contextWindow 1,048,576; maxTokens
		// comes from the same feed (131,072 / 393,216 / 307,200).
		"zai_auto":                 {Reasoning: true, ThinkingFormat: "qwen", ContextWindow: 1000000, MaxOutput: 131072},
		"zai_auto-fast":            {Reasoning: true, ThinkingFormat: "qwen", ContextWindow: 1000000, MaxOutput: 393216},
		"zai_glm-x-preview":        {Reasoning: true, ThinkingFormat: "qwen", ContextWindow: 1000000, MaxOutput: 307200},
		"zaicoding_glm-5.3":        {Reasoning: true, ThinkingFormat: "qwen", ContextWindow: 1000000, MaxOutput: 307200},
		"zai_glm-5.3-flash":        {Reasoning: true, ThinkingFormat: "qwen", ContextWindow: 1000000, MaxOutput: 131072},
		"zai_glm-5.3-flashx-legal": {Reasoning: true, ThinkingFormat: "qwen", ContextWindow: 1000000, MaxOutput: 307200},
	},
}

func init() {
	kiroGpt56 := Capabilities{
		Vision: true, Reasoning: true, Search: true, Tools: true,
		ThinkingFormat: "openai", ThinkingCanDisable: new(true),
		ContextWindow: 272000, MaxOutput: 128000,
	}
	providerCapabilities["kiro"] = map[string]Capabilities{
		// "auto" is Kiro's router mode, not a model in the synced catalog, so
		// no pattern row or catalog entry resolves it. Without this the entry
		// reads as text-only and image turns on kiro/auto are stripped.
		"auto":                           {Vision: true},
		"gpt-5.6-sol":                    kiroGpt56,
		"gpt-5.6-terra":                  kiroGpt56,
		"gpt-5.6-luna":                   kiroGpt56,
		"gpt-5.6-sol-thinking":           kiroGpt56,
		"gpt-5.6-terra-thinking":         kiroGpt56,
		"gpt-5.6-luna-thinking":          kiroGpt56,
		"gpt-5.6-sol-agentic":            kiroGpt56,
		"gpt-5.6-terra-agentic":          kiroGpt56,
		"gpt-5.6-luna-agentic":           kiroGpt56,
		"gpt-5.6-sol-thinking-agentic":   kiroGpt56,
		"gpt-5.6-terra-thinking-agentic": kiroGpt56,
		"gpt-5.6-luna-thinking-agentic":  kiroGpt56,
	}

	providerCapabilities["ollama"] = map[string]Capabilities{
		"deepseek-v4.1-flash:cloud": {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "deepseek", ContextWindow: 1000000, MaxOutput: 384000},
	}

	// gemini-web overrides the generic `*gemini-3*` pattern row. The web surface
	// and the API surface both answer `gemini-3*` requests, but they are not the
	// same product, and the pattern row was written for the API. What the site's
	// own composer offers is text, images and three thinking levels: no audio,
	// no video, and no search toggle the executor can set. Declaring them
	// would advertise controls that silently do nothing.
	//
	// Vision is set because the site's own composer accepts an image: the
	// bytes go to Google's content-push service and the path it returns
	// travels with the turn. That is the same attachment mechanism the
	// reference bridge uses, and it was verified live against
	// gemini.google.com on 2026-10-20.
	//
	// "gemini-level" is the site's own enum (low/medium/high) and it cannot be
	// turned off: level 1 is thinking's own floor.
	//
	// Every catalogued name is listed, not only the versioned ones: a name that
	// falls through to the generic `*gemini-3*` pattern row would advertise the
	// API surface's search flag, which is the outcome this override exists to
	// prevent.
	geminiWebCaps := Capabilities{Vision: true, Tools: true, Reasoning: true, ThinkingFormat: "gemini-level", ThinkingCanDisable: new(false)}
	// The Lite models do not think: the site's registry publishes no
	// reasoning level for them, and their own names say so. Advertising a
	// thinking level for a model that has none is the outcome the override
	// exists to prevent.
	geminiWebLiteCaps := Capabilities{Vision: true, Tools: true, ThinkingFormat: "gemini-level", ThinkingCanDisable: new(false)}
	// gemini-image (the image composer upstream added to the web registry,
	// decolua/9router@5f925cf9, kind image, params n/size) takes an image
	// input like the chat surface and emits one, carries no thinking level
	// of its own, and keeps the shared *gemini*image* window.
	geminiWebImageCaps := Capabilities{Vision: true, ImageOutput: true, Tools: true, ContextWindow: 1048576}
	providerCapabilities["gemini-web"] = map[string]Capabilities{
		"gemini-image":          geminiWebImageCaps,
		"gemini-3.1-pro":        geminiWebCaps,
		"gemini-3.7-flash":      geminiWebCaps,
		"gemini-3.1-flash-lite": geminiWebLiteCaps,
		"gemini-pro":            geminiWebCaps,
		"gemini-flash":          geminiWebCaps,
		"gemini-flash-lite":     geminiWebLiteCaps,
		"gemini-argon":          geminiWebCaps,
		"gemini-3-pro":          geminiWebCaps,
		"gemini-4-argon":        geminiWebCaps,
		"gemini-hydrogen":       geminiWebCaps,
		"gemini-4-hydrogen":     geminiWebCaps,
	}

	providerCapabilities["google-ai-plan"] = map[string]Capabilities{
		// Flash-Lite on the Google AI Ultra plan (upstream decolua/9router
		// d661a58a capabilities.js). The unversioned alias tracks the newest
		// Flash-Lite: without this exact row it matched the generic *gemini*
		// pattern (vision + search, no reasoning, no output limit). Upstream
		// declares no per-model entry for the plan's other models — they resolve
		// through the shared Gemini tables exactly as upstream's PATTERN rows do.
		"gemini-flash-lite-latest": {
			Vision:             true,
			AudioInput:         true,
			VideoInput:         true,
			Reasoning:          true,
			Search:             true,
			ThinkingFormat:     "gemini-level",
			ThinkingCanDisable: new(false),
			ContextWindow:      1048576,
			MaxOutput:          65536,
		},
	}

	providerCapabilities["opencode-go"] = map[string]Capabilities{
		"glm-5.3-flash": {
			Vision: true, VideoInput: true, PDF: true, Reasoning: true, Tools: true,
			ThinkingFormat: "openai", ThinkingCanDisable: new(false),
			ContextWindow: 1000000, MaxOutput: 131072,
		},
		// OpenCode Go's claude-haiku-5-5 rejects `thinking.type.enabled` — the shape
		// the global *claude*haiku* pattern sends — with 400: `"thinking.type.enabled"
		// is not supported for this model. Use "thinking.type.adaptive" and
		// "output_config.effort"`. claude-adaptive emits exactly that pair, so the id
		// is pinned here for this lane only. Limits follow the model, not the
		// pattern: the upstream catalog reports 1M context / 128k output, and the
		// provider override short-circuits the catalog overlay, so maxOutput must
		// be stated here too. Port of upstream decolua/9router
		// open-sse/providers/capabilities.js (opencode-go pin, 8aef7480).
		"claude-haiku-5-5": {Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-adaptive", ContextWindow: 1000000, MaxOutput: 128000},
		// Per-gateway windows the family patterns mis-guess, pinned to the
		// provider's own go feed (limit.context/output, probed live) — the same
		// numbers models.dev's opencode-go entry files. Only the window is
		// pinned here; maxOutput and thinking shape stay on the upstream-synced
		// family resolution (the fixture pins those), and the live feed supplies
		// the gateway's exact output cap when a connection exists.
		"hy4-preview":                {Tools: true, ContextWindow: 1024000},
		"hy4":                        {Tools: true, ContextWindow: 1048576, MaxOutput: 65536},
		"hy4-flash-free":             {Tools: true, ContextWindow: 1048576, MaxOutput: 65536},
		"hy3":                        {Reasoning: true, Tools: true, ThinkingFormat: "hunyuan", ContextWindow: 256000},
		"muse-spark-1.2-contributor": {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 1048576, MaxOutput: 131072},
		"muse-spark-1.3-contributor": {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "openai", ForcedToolChoice: new(false), ContextWindow: 1048576, MaxOutput: 131072},
		"beam-free":                  {Tools: true, ContextWindow: 1048576, MaxOutput: 131072},
	}

	// OpenCode Zen serves the same free ids as the free lane on the fast PAYG
	// lane; the family patterns mis-guess ling/nemotron there too. Only the
	// window is pinned — the thinking shape stays on the upstream pattern
	// resolution (the fixture pins it), and the live zen feed supplies the
	// gateway's exact numbers when a connection exists.
	providerCapabilities["opencode-zen"] = map[string]Capabilities{
		"ling-3.0-flash-fin-free":     {Reasoning: true, Tools: true, ContextWindow: 262144},
		"nemotron-3-ultra-free":       {Reasoning: true, Tools: true, ContextWindow: 1000000},
		"nemotron-3.5-lightning-free": {Reasoning: true, Tools: true, ContextWindow: 262144, MaxOutput: 262144},
		"hy4-flash-free":              {Tools: true, ContextWindow: 1048576, MaxOutput: 65536},
	}

	providerCapabilities["nous"] = map[string]Capabilities{
		"meituan/longcat-2.0:free":         {Tools: true, Reasoning: true, ThinkingFormat: "nous", ContextWindow: 1048756, MaxOutput: 262144},
		"meituan/longcat-2.5-preview:free": {Tools: true, Vision: true, Reasoning: true, ThinkingFormat: "nous", ContextWindow: 1048576, MaxOutput: 131072},
		"stepfun/step-5-preview:free":      {Tools: true, Vision: true, VideoInput: true, Reasoning: true, ThinkingFormat: "nous", ContextWindow: 1000000, MaxOutput: 64000},
		"upstage/solar-mini4:free":         {Tools: true, Reasoning: true, ThinkingFormat: "nous", ContextWindow: 524288, MaxOutput: 131072},
		"stepfun/step-3.7-flash:free":      {Tools: true, Vision: true, VideoInput: true, Reasoning: true, ThinkingFormat: "nous", ContextWindow: 262144, MaxOutput: 256000},
		"poolside/laguna-s-2.1:free":       {Tools: true, Reasoning: true, ThinkingFormat: "nous", ContextWindow: 262144, MaxOutput: 131072},
		"poolside/laguna-xs-2.1:free":      {Tools: true, Reasoning: true, ThinkingFormat: "nous", ContextWindow: 262144, MaxOutput: 32768},
		"stealth/missingno":                {Tools: true, Reasoning: true, ThinkingFormat: "nous", ContextWindow: 262144, MaxOutput: 131072},
		"stealth/tinsel-alpha":             {Tools: true, Reasoning: true, ThinkingFormat: "nous", ForcedToolChoice: new(false), ContextWindow: 262144, MaxOutput: 131072},
	}

	// Published-alias keys ("cx", "oc", "ocz", ...) are resolved through
	// providerCapsTable's ResolveAlias retry, so no per-alias table copies
	// are registered here — a new alias needs no caps-table edit.

	// The global mcode site serves the identical catalog, so it shares the
	// table rather than restating it (upstream
	// PROVIDER_CAPABILITIES["minimax-code-global"] = PROVIDER_CAPABILITIES["minimax-code"]).
	providerCapabilities["minimax-code-global"] = providerCapabilities["minimax-code"]
	// The CN direct lane serves the same catalog as the global one (upstream
	// PROVIDER_CAPABILITIES["minimax-cn"] = PROVIDER_CAPABILITIES.minimax).
	providerCapabilities["minimax-cn"] = providerCapabilities["minimax"]

	// zcode: ZCode start-plan lane. The gateway accepts the Anthropic Messages
	// wire with the same GLM models as the apikey lane; thinking follows the
	// zai format (the executor already maps it).
	//
	// glm-5.4 is published by the models.dev coding-plan feed
	// (`zai-coding-plan`/`zhipuai-coding-plan`) with a 1M window. It is not yet
	// in upstream's static capabilities table, whose `*glm-5*` catch-all would
	// otherwise answer 200k. Keep the static fallback here, and let the
	// catalog alias in catalog_sync.go make the feed authoritative when loaded.
	providerCapabilities["zcode"] = map[string]Capabilities{
		"glm-5.3":       {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "zai", ThinkingCanDisable: new(false), ContextWindow: 1000000, MaxOutput: 131072},
		"glm-5.3-flash": {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "zai", ThinkingCanDisable: new(false), ContextWindow: 1000000, MaxOutput: 131072},
		"glm-5.4":       {Vision: true, VideoInput: true, PDF: true, Reasoning: true, Tools: true, ThinkingFormat: "zai", ThinkingCanDisable: new(false), ContextWindow: 1000000, MaxOutput: 131072},
	}
	// Sidehop (sidehop): OpenAI-compatible API key gateway. Windows and tool
	// support are from GET https://api.sidehop.com/v1/models (context_length,
	// capabilities.tool_calls).
	providerCapabilities["sidehop"] = map[string]Capabilities{
		"deepseek-v4.1-flash-1214":            {Tools: true, ContextWindow: 1048576},
		"kimi-k3.1-pro":                       {Tools: true, ContextWindow: 1048576},
		"deepseek-v4.1-flash":                 {Tools: true, ContextWindow: 1048576},
		"deepseek-v4-pro":                     {Tools: true, ContextWindow: 1000000},
		"deepseek-v3.2":                       {Tools: true, ContextWindow: 163840},
		"deepseek-v4.1-flash-1017":            {Tools: true, ContextWindow: 1048576},
		"kimi-k3":                             {Tools: true, ContextWindow: 1048576},
		"glm-5.4":                             {Tools: true, ContextWindow: 1000000},
		"glm-5.3":                             {Tools: true, ContextWindow: 1048576},
		"glm-5.3-flash":                       {Tools: true, ContextWindow: 262144},
		"minimax-m3.1-flash":                  {Tools: true, ContextWindow: 1000000},
		"muse-ember-1.1":                      {Tools: true, ContextWindow: 1048576},
		"mistral-5-flash":                     {Tools: true, ContextWindow: 1048576},
		"muse-glimmer-1.5":                    {Tools: true, ContextWindow: 1048576},
		"gpt-oss-120b":                        {Tools: true, ContextWindow: 131072},
		"gpt-oss-20b":                         {Tools: true, ContextWindow: 131072},
		"qwen3.5-9b":                          {Tools: true, ContextWindow: 262144},
		"qwen3-235b-a22b-2507":                {Tools: true, ContextWindow: 131072},
		"qwen4-35b-a3b":                       {Tools: true, ContextWindow: 1048576},
		"gemma-4-31b":                         {Tools: true, ContextWindow: 262144},
		"gemma-4-26b-a4b":                     {Tools: true, ContextWindow: 262144},
		"deepseek-v4.1-flash-uncensored":      {Tools: true, ContextWindow: 1048576},
		"glm-5.3-flash-uncensored":            {Tools: true, ContextWindow: 262144},
		"abliterated-large-flash-v2":          {Tools: true, ContextWindow: 1000000},
		"abliterated-large-v2":                {Tools: true, ContextWindow: 1000000},
		"abliterated-large-flash":             {Tools: true, ContextWindow: 1000000},
		"deepseek-v4.1-flash-1017-uncensored": {Tools: true, ContextWindow: 1000000},
		"qwen3.6-plus-uncensored":             {Tools: true, ContextWindow: 1000000},
		"gemma-4-26b-a4b-uncensored":          {ToolsDeclared: explicitBool(false), ContextWindow: 262144},
		"glm-4.7-flash-heretic":               {Tools: true, ContextWindow: 200000},
		"venice-uncensored-1.2":               {ToolsDeclared: explicitBool(false), ContextWindow: 128000},
		"venice-uncensored-role-play":         {ToolsDeclared: explicitBool(false), ContextWindow: 128000},
		"kimi-k3.1-pro-abliterated":           {Tools: true, ContextWindow: 1048576},
	}
	// DaoXE (daoxe) — OpenAI-compatible free tier
	providerCapabilities["daoxe"] = map[string]Capabilities{
		"gpt-4o":        {Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 128000, MaxOutput: 16384},
		"gpt-4o-mini":   {Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 128000, MaxOutput: 16384},
		"gpt-3.5-turbo": {Tools: true},
	}

	// Cloudflare AI (workers-ai). Mistral Small 3.1 and Kimi K2.6 are vision
	// models: keep their image_url parts instead of flattening them to text.
	// Cloudflare AI speaks the OpenAI wire format, so they take openai thinking.
	// Kimi K2.6 uses the kimi thinking level set (levelMax) per the fixture.
	providerCapabilities["cloudflare-ai"] = map[string]Capabilities{
		"@cf/mistralai/mistral-small-3.1-24b-instruct": {Vision: true, Tools: true, ThinkingFormat: "openai"},
		"@cf/moonshotai/kimi-k2.6":                     {Vision: true, Reasoning: true, Tools: true, ThinkingFormat: "kimi", ContextWindow: 262144, MaxOutput: 256000},
		// Workers AI truncates well below the vendor API window; models.dev's
		// cloudflare-workers-ai entry carries the per-gateway figures. Without
		// them the family patterns published the vendor window (1M for a 32k
		// qwen-coder endpoint) or the 128k floor.
		// Thinking shapes follow upstream's pattern resolution (the fixture pins
		// them): *qwen*coder* and the generic *qwen* row give the qwen format,
		// and deepseek-r1-distill matches *qwen* before *deepseek-r* upstream.
		// Only the limits are the models.dev gateway figures.
		"@cf/qwen/qwen2.5-coder-32b-instruct":          {Reasoning: true, ThinkingFormat: "qwen", ContextWindow: 32768, MaxOutput: 32768},
		"@cf/qwen/qwq-32b":                             {Reasoning: true, ThinkingFormat: "qwen", ThinkingCanDisable: new(false), ContextWindow: 24000, MaxOutput: 24000},
		"@cf/deepseek-ai/deepseek-r1-distill-qwen-32b": {Reasoning: true, ThinkingFormat: "qwen", ContextWindow: 80000, MaxOutput: 80000},
		"@cf/meta/llama-3.3-70b-instruct-fp8-fast":     {Tools: true, ContextWindow: 24000, MaxOutput: 24000},
		"@cf/google/gemma-4-26b-a4b-it":                {Vision: true, Tools: true, ContextWindow: 256000, MaxOutput: 16384},
	}

	// NaN.Builders (nanbuilders) — OpenAI-compatible free tier
	providerCapabilities["nanbuilders"] = map[string]Capabilities{
		"gpt-4o":        {Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 128000, MaxOutput: 16384},
		"gpt-4o-mini":   {Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 128000, MaxOutput: 16384},
		"gpt-3.5-turbo": {Tools: true},
	}

	// OpenAdapter (openadapter) — OpenAI-compatible free tier
	providerCapabilities["openadapter"] = map[string]Capabilities{
		"gpt-4o":        {Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 128000, MaxOutput: 16384},
		"gpt-4o-mini":   {Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "openai", ContextWindow: 128000, MaxOutput: 16384},
		"gpt-3.5-turbo": {Tools: true},
	}

	// "nan" is the provider id (RegistryAliases publishes it verbatim); the
	// table is keyed "nanbuilders". Not an alias — the bridge stays.
	providerCapabilities["nan"] = providerCapabilities["nanbuilders"]

	// Doubao Seed 2.0 family — volcengine/byteplus publish 256000 (pro/lite/mini)
	// and 262144 (code) per models.dev; the ark/sumopod resellers serve the same
	// weights. Only the window is pinned: upstream declares no reasoning for
	// these ids (the fixture pins that), so adding Reasoning here would offer
	// thinking levels the provider does not publish.
	seedPro := Capabilities{Tools: true, ContextWindow: 256000, MaxOutput: 128000}
	seedLite := Capabilities{Tools: true, ContextWindow: 256000, MaxOutput: 131072}
	seedCode := Capabilities{Tools: true, ContextWindow: 262144, MaxOutput: 131072}
	providerCapabilities["volcengine-ark"] = map[string]Capabilities{
		"Doubao-Seed-2.0-pro":  seedPro,
		"Doubao-Seed-2.0-lite": seedLite,
		"Doubao-Seed-2.0-Code": seedCode,
		"Doubao-Seed-Code":     seedCode,
	}
	providerCapabilities["byteplus"] = map[string]Capabilities{
		"seed-2-0-pro":         seedPro,
		"seed-2-0-lite":        seedLite,
		"seed-2-0-lite-260228": seedLite,
		"seed-2-0-mini":        seedLite,
		"seed-2-0-mini-260215": seedLite,
		"seed-2-0-code":        seedCode,
	}
	providerCapabilities["sumopod"] = map[string]Capabilities{
		"seed-2-0-pro":  seedPro,
		"seed-2-0-lite": seedLite,
		"seed-2-0-mini": seedLite,
		"seed-2-0-code": seedCode,
		"gpt-4o":        {Vision: true, Search: true, Tools: true, ContextWindow: 128000, MaxOutput: 16384},
		"gpt-4o-mini":   {Vision: true, Search: true, Tools: true, ContextWindow: 128000, MaxOutput: 16384},
	}

	// llama-3.3-70b / llama-3.2-3b / Hermes-3 / QwQ carry the vendor 131072
	// window (models.dev openrouter meta-llama entries); the reseller lanes
	// (hyperbolic/nebius/fireworks/cerebras/openadapter/venice) had no row and
	// fell to the 128k floor. maxOutput stays on the family resolution.
	llama33 := Capabilities{Tools: true, ContextWindow: 131072}
	llama32_3b := Capabilities{Tools: true, ContextWindow: 131072}
	providerCapabilities["hyperbolic"] = map[string]Capabilities{
		"meta-llama/Llama-3.3-70B-Instruct":   llama33,
		"meta-llama/Llama-3.2-3B-Instruct":    llama32_3b,
		"NousResearch/Hermes-3-Llama-3.1-70B": {Tools: true, ContextWindow: 131072},
		"Qwen/QwQ-32B":                        {Reasoning: true, Tools: true, ThinkingFormat: "qwen", ThinkingCanDisable: new(false), ContextWindow: 131072},
	}
	providerCapabilities["nebius"] = map[string]Capabilities{
		"meta-llama/Llama-3.3-70B-Instruct": llama33,
	}
	providerCapabilities["fireworks"] = map[string]Capabilities{
		"accounts/fireworks/models/llama-v3p3-70b-instruct": llama33,
	}
	providerCapabilities["cerebras"] = map[string]Capabilities{
		"llama-3.3-70b": llama33,
	}
	providerCapabilities["openadapter"]["meta-llama/llama-3.3-70b-instruct"] = llama33
	providerCapabilities["venice"] = map[string]Capabilities{
		"hermes-3-llama-3.1-405b": {Tools: true, ContextWindow: 131072},
	}

	// nemotron-3-super-120b-a12b: 262144 on every gateway that files it
	// (models.dev openrouter/kilo/vercel). bazaarlink/bzl had no row.
	nemotronSuper := Capabilities{Reasoning: true, Tools: true, ContextWindow: 262144, MaxOutput: 16384}
	providerCapabilities["bazaarlink"] = map[string]Capabilities{"nemotron-3-super-120b-a12b": nemotronSuper}

	// pixtral-12b: mistral files 128000/128000 (models.dev); the dated id is
	// the same model. pixtral-large/mistral-small-4/saba have no published
	// window yet and keep the conservative default.
	providerCapabilities["mistral"] = map[string]Capabilities{
		"mistral-large-latest": {Vision: true, Tools: true, ContextWindow: 1048576},
		"mistral-large-4":      {Vision: true, Tools: true, ContextWindow: 1048576},
		"mistral-large-4-0":    {Vision: true, Tools: true, ContextWindow: 1048576},
		"pixtral-12b-2409":     {Vision: true, Tools: true, ContextWindow: 128000, MaxOutput: 128000},
	}

	// Cloudflare llama-3.1 fast/awq variants share the 32000 window the
	// fp8 sibling files (models.dev cloudflare-workers-ai).
	providerCapabilities["cloudflare-ai"]["@cf/meta/llama-3.1-8b-instruct-fp8-fast"] = Capabilities{ContextWindow: 32000, MaxOutput: 32000}
	providerCapabilities["cloudflare-ai"]["@cf/meta/llama-3.1-8b-instruct-awq"] = Capabilities{ContextWindow: 32000, MaxOutput: 32000}
	providerCapabilities["cloudflare-ai"]["@cf/meta/llama-3.1-70b-instruct-fp8-fast"] = Capabilities{ContextWindow: 32000, MaxOutput: 32000}

	// Cursor serves the real Anthropic models under its own ids: claude-4.5-*
	// are the 4.5 family (200000/64000 vendor window), claude-4.6-* the 4.6
	// family (1M/128000). The *claude* pattern carries no window, so these fell
	// to the 128k floor. Reasoning/thinking stay on the pattern (fixture-pinned).
	cursorClaude45 := Capabilities{Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-budget", ContextWindow: 200000, MaxOutput: 64000}
	cursorClaude46 := Capabilities{Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-budget", ContextWindow: 1000000, MaxOutput: 128000}
	providerCapabilities["cursor"] = map[string]Capabilities{
		"claude-4.5-haiku":                  cursorClaude45,
		"claude-4.5-sonnet":                 cursorClaude45,
		"claude-4.5-sonnet-thinking":        cursorClaude45,
		"claude-4.5-opus":                   cursorClaude45,
		"claude-4.5-opus-high":              cursorClaude45,
		"claude-4.5-opus-high-thinking":     cursorClaude45,
		"claude-4.6-opus-max":               cursorClaude46,
		"claude-4.6-sonnet-medium-thinking": cursorClaude46,
	}

	// perplexity-agent routes claude-sonnet-4-6 to the vendor model (1M/128000).
	providerCapabilities["perplexity-agent"] = map[string]Capabilities{
		"anthropic/claude-sonnet-4-6": {Vision: true, Reasoning: true, Search: true, Tools: true, ThinkingFormat: "claude-budget", ContextWindow: 1000000, MaxOutput: 128000},
	}

	// kenari free ids: llama-3.3-70b carries the vendor 131072 window; the
	// nemotron-3.5-super-vl free tier files 1M/131072 (models.dev openrouter).
	providerCapabilities["kenari"] = map[string]Capabilities{
		"llama-3-3-70b-instruct:free":       {Tools: true, ContextWindow: 131072},
		"nemotron-3-5-super-vl:free":        {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000, MaxOutput: 131072},
		"nvidia/nemotron-3.5-super-vl:free": {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000, MaxOutput: 131072},
	}

	// synthetic's NVFP4 quantization of nemotron-3-super-120b-a12b serves the
	// same 262144 window as the base weights (models.dev openrouter/kilo).
	providerCapabilities["synthetic"] = map[string]Capabilities{
		"hf:nvidia/NVIDIA-Nemotron-3-Super-120B-A12B-NVFP4": {Reasoning: true, Tools: true, ContextWindow: 262144, MaxOutput: 16384},
	}

	// kenari's dots-3-note-preview free tier files 512000 (models.dev openrouter
	// dots-studio/dots-3-note-preview:free).
	providerCapabilities["kenari"]["dots-3-note-preview:free"] = Capabilities{Reasoning: true, Tools: true, ContextWindow: 512000}

	// kimchi's nemotron-3-ultra-fp4 is the FP4 quantization of nemotron-3-ultra
	// (1M window on the free tier, models.dev openrouter/nvidia).
	providerCapabilities["kimchi"] = map[string]Capabilities{
		"nemotron-3-ultra-fp4": {Vision: true, Reasoning: true, Tools: true, ContextWindow: 1000000},
	}

	initPatternIndex()
}

var (
	providerTokenLimitsMu sync.RWMutex
	providerTokenLimits   = map[string]map[string][2]int{
		// CodeBuddy's product-config catalog, the same figures codebuddy-cn
		// declares in providerCapabilities. codebuddy-intl serves the same ids
		// but resolves its own thinking levels, so only the limits are shared.
		"codebuddy-intl": {
			"glm-5.2":             {1000000, 131072},
			"glm-5.1":             {200000, 48000},
			"glm-5.3":             {1000000, 131072},
			"glm-5.3-flash":       {1000000, 131072},
			"minimax-m3":          {512000, 524288},
			"kimi-k2.5":           {164000, 32000},
			"deepseek-v4-pro":     {1000000, 393216},
			"deepseek-v4.1-flash": {1000000, 393216},
		},
		// TrustedRouter's GET /v1/models: context_length and
		// top_provider.max_completion_tokens for each seeded id. Fallback only;
		// the live feed carries the same fields for the whole list.
		"trustedrouter": {
			"deepseek/deepseek-v4-flash":   {1048576, 393216},
			"deepseek/deepseek-v4.1-flash": {1048576, 943718},
			"anthropic/claude-opus-5.6":    {1000000, 128000},
			"anthropic/claude-sonnet-5.6":  {1000000, 128000},
			"openai/gpt-5.6-sol":           {1050000, 128000},
			"openai/gpt-5.4-mini":          {400000, 128000},
			"google/gemini-3.8-flash":      {1048576, 65536},
			"z-ai/glm-5.4":                 {1048576, 131072},
			"moonshotai/kimi-k3.1-pro":     {1048576, 943718},
			"qwen/qwen3.8-max":             {1000000, 131072},
			"minimax/minimax-m4":           {1048576, 262144},
		},
	}
)
