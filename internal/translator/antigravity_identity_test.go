package translator_test

import (
	json "encoding/json/v2"
	"strings"
	"testing"

	"9router/proxy/internal/translator"
)

// Native request identity (upstream decolua/9router 2ed59a16,
// open-sse/executors/antigravity.js buildIdeIdentity): requestId and labels
// describe the same trajectory and step, so they are always built together.
// Labels live on the Antigravity envelope wrapper (metadata the IDE client
// sends), NOT on the inner Gemini request — Google generateContent rejects an
// unknown "labels" field at the request root ("Unknown name labels").
func TestWrapForAntigravity_NativeIdentityLabels(t *testing.T) {
	geminiBody := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]},{"role":"model","parts":[{"text":"yo"}]}]}`)
	wrapped, err := translator.WrapForAntigravity(geminiBody, "proj-1", "gemini-3-flash", "sess-identity")
	if err != nil {
		t.Fatalf("WrapForAntigravity failed: %v", err)
	}

	var req translator.AntigravityRequest
	if err := json.Unmarshal(wrapped, &req); err != nil {
		t.Fatalf("unmarshal wrapper: %v", err)
	}
	// Wrapper keeps the native trajectory labels beside the requestId.
	labels := req.Labels
	if len(labels) == 0 {
		t.Fatalf("native identity labels missing from wrapper: %v", req.Labels)
	}
	parts := strings.Split(req.RequestID, "/")
	if len(parts) != 5 {
		t.Fatalf("requestId %q not in agent/<conv>/<ts>/<trajectory>/<step> shape", req.RequestID)
	}
	if got := labels["trajectory_id"]; got != parts[3] {
		t.Errorf("labels.trajectory_id = %v, want %s (the requestId's own trajectory)", got, parts[3])
	}
	// Two contents: step = 2*2-1 = 3, so the zero-based last_step_index is 2.
	if got := labels["last_step_index"]; got != "2" {
		t.Errorf("labels.last_step_index = %v, want \"2\"", got)
	}
	for _, key := range []string{"used_claude", "used_claude_conservative"} {
		if got := labels[key]; got != "false" {
			t.Errorf("labels.%s = %v, want \"false\" on a Gemini model", key, got)
		}
	}
	// The inner Gemini request must not carry labels.
	inner := unwrapInnerRequest(t, wrapped)
	if _, ok := inner["labels"]; ok {
		t.Errorf("inner Gemini request must not carry labels, got %v", inner["labels"])
	}
}

func TestWrapForAntigravity_IdentityLabelsMarkClaudeTurns(t *testing.T) {
	geminiBody := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	wrapped, err := translator.WrapForAntigravity(geminiBody, "proj-1", "claude-sonnet-5-5", "sess-claude")
	if err != nil {
		t.Fatalf("WrapForAntigravity failed: %v", err)
	}

	var req translator.AntigravityRequest
	if err := json.Unmarshal(wrapped, &req); err != nil {
		t.Fatalf("unmarshal wrapper: %v", err)
	}
	labels := req.Labels
	if len(labels) == 0 {
		t.Fatalf("identity labels missing from wrapper: %v", req.Labels)
	}
	// One content: step = 1, so last_step_index is 0 and the id's own
	// trajectory names the cascade.
	if got := labels["last_step_index"]; got != "0" {
		t.Errorf("labels.last_step_index = %v, want \"0\"", got)
	}
	if got := labels["trajectory_id"]; got != strings.Split(req.RequestID, "/")[3] {
		t.Errorf("labels.trajectory_id = %v, want the requestId's own trajectory", got)
	}
	for _, key := range []string{"used_claude", "used_claude_conservative"} {
		if got := labels[key]; got != "true" {
			t.Errorf("labels.%s = %v, want \"true\" on a Claude model", key, got)
		}
	}
	// The inner Gemini request must not carry labels.
	inner := unwrapInnerRequest(t, wrapped)
	if _, ok := inner["labels"]; ok {
		t.Errorf("inner Gemini request must not carry labels, got %v", inner["labels"])
	}
}

// Caller labels are kept on the envelope; the identity labels win on
// collision (upstream: transformedRequest.labels = { ...callerLabels,
// ...identity.labels }). Labels are wrapper metadata; the inner Gemini
// request carries none.
func TestWrapForAntigravity_CallerLabelsMergeUnderIdentity(t *testing.T) {
	geminiBody := []byte(`{"labels":{"client_tag":"keep","trajectory_id":"caller-owned"},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	wrapped, err := translator.WrapForAntigravity(geminiBody, "proj-1", "gemini-3-flash", "sess-merge")
	if err != nil {
		t.Fatalf("WrapForAntigravity failed: %v", err)
	}

	var req translator.AntigravityRequest
	if err := json.Unmarshal(wrapped, &req); err != nil {
		t.Fatalf("unmarshal wrapper: %v", err)
	}
	labels := req.Labels
	if len(labels) == 0 {
		t.Fatalf("identity labels missing from wrapper: %v", req.Labels)
	}
	if got := labels["trajectory_id"]; got != strings.Split(req.RequestID, "/")[3] {
		t.Errorf("labels.trajectory_id = %v, want the identity's trajectory to win on collision", got)
	}
	// The inner Gemini request must not carry labels.
	inner := unwrapInnerRequest(t, wrapped)
	if _, ok := inner["labels"]; ok {
		t.Errorf("inner Gemini request must not carry labels, got %v", inner["labels"])
	}
}

func TestWrapAntigravityImageRequest_NativeIdentityLabels(t *testing.T) {
	wrapped, err := translator.WrapAntigravityImageRequest("a cat", "", "proj-1", "gemini-3-flash-image", "1:1", "sess-image")
	if err != nil {
		t.Fatalf("WrapAntigravityImageRequest failed: %v", err)
	}

	var req translator.AntigravityRequest
	if err := json.Unmarshal(wrapped, &req); err != nil {
		t.Fatalf("unmarshal wrapper: %v", err)
	}
	inner := unwrapInnerRequest(t, wrapped)
	labels, ok := inner["labels"].(map[string]any)
	if !ok {
		t.Fatalf("native identity labels missing from image inner request: %v", inner)
	}
	if got := labels["trajectory_id"]; got != strings.Split(req.RequestID, "/")[3] {
		t.Errorf("labels.trajectory_id = %v, want the requestId's own trajectory", got)
	}
	if got := labels["last_step_index"]; got != "0" {
		t.Errorf("labels.last_step_index = %v, want \"0\" (single-turn image gen)", got)
	}
}

// Gemini 4 models reject sampling parameters; the native client never sends
// them (upstream stripGemini4SamplingParams).
func TestWrapForAntigravity_HydrogenStripsSamplingParams(t *testing.T) {
	geminiBody := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"temperature":0.7,"topP":0.9,"topK":30,"maxOutputTokens":200000}}`)
	wrapped, err := translator.WrapForAntigravity(geminiBody, "proj-1", "gemini-4-hydrogen", "sess-hydrogen")
	if err != nil {
		t.Fatalf("WrapForAntigravity failed: %v", err)
	}

	inner := unwrapInnerRequest(t, wrapped)
	gc, ok := inner["generationConfig"].(map[string]any)
	if !ok {
		t.Fatalf("generationConfig missing from inner request: %v", inner)
	}
	for _, key := range []string{"temperature", "topP", "topK"} {
		if _, present := gc[key]; present {
			t.Errorf("generationConfig.%s = %v, want stripped on a Gemini 4 model", key, gc[key])
		}
	}
	if v, _ := gc["maxOutputTokens"].(float64); v != 200000 {
		t.Errorf("generationConfig.maxOutputTokens = %v, want 200000 preserved", v)
	}
}

func TestWrapAntigravityImageRequest_HydrogenStripsSamplingParams(t *testing.T) {
	wrapped, err := translator.WrapAntigravityImageRequest("a cat", "", "proj-1", "gemini-4-hydrogen-image", "1:1", "sess-hydrogen-image")
	if err != nil {
		t.Fatalf("WrapAntigravityImageRequest failed: %v", err)
	}

	inner := unwrapInnerRequest(t, wrapped)
	gc, ok := inner["generationConfig"].(map[string]any)
	if !ok {
		t.Fatalf("generationConfig missing from image inner request: %v", inner)
	}
	for _, key := range []string{"temperature", "topP", "topK"} {
		if _, present := gc[key]; present {
			t.Errorf("generationConfig.%s = %v, want stripped on a Gemini 4 model", key, gc[key])
		}
	}
	if _, present := gc["imageConfig"]; !present {
		t.Error("generationConfig.imageConfig must survive the sampling strip")
	}
}
