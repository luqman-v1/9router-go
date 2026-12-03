package media

import (
	"encoding/base64"
	"testing"

	"9router/proxy/internal/codexplan"
	"9router/proxy/internal/handlers/chat"
)

// codexplanTestToken builds the smallest JWT the resolver accepts: a header, a
// payload carrying the namespaced auth block, and a signature nobody checks.
// An empty plan writes the auth block without a chatgpt_plan_type, which is the
// "claim present, tier unknown" case.
func codexplanTestToken(plan string) string {
	auth := "{}"
	if plan != "" {
		auth = `{"chatgpt_plan_type":"` + plan + `"}`
	}
	payload := `{"https://api.openai.com/auth":` + auth + `}`
	return "header." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".sig"
}

// planType is the image lane's read of the shared resolver, with the two fields
// the resolver takes pulled off the connection the same way the lane does.
func planType(connData *chat.ConnectionData) string {
	if connData == nil {
		return codexplan.Type("", nil)
	}
	return codexplan.Type(chat.ExtractAPIKey(connData), connData.ProviderSpecificData)
}

// Upstream b08f12d5: the codex image lane resolves the ChatGPT plan at request
// time from token claims, then the stored providerSpecificData, and rejects
// "free" while allowing unknown plans. The resolver itself now lives in
// internal/codexplan (chat rotation reads the same answer); these cases pin the
// image lane's use of it.

func TestCodexPlanTypeFromTokenClaims(t *testing.T) {
	connData := &chat.ConnectionData{
		APIKey: codexplanTestToken("free"),
		ProviderSpecificData: map[string]any{
			"chatgptPlanType": "plus", // stored value is stale once the token carries a plan
		},
	}
	if got := planType(connData); got != "free" {
		t.Errorf("planType = %q, want the token claim free", got)
	}
}

func TestCodexPlanTypeFallsBackToStoredValue(t *testing.T) {
	connData := &chat.ConnectionData{
		APIKey: "sk-not-a-jwt",
		ProviderSpecificData: map[string]any{
			"chatgptPlanType": "pro",
		},
	}
	if got := planType(connData); got != "pro" {
		t.Errorf("planType = %q, want the stored pro", got)
	}
}

func TestCodexPlanTypeUnknownStaysUnknown(t *testing.T) {
	if got := planType(&chat.ConnectionData{APIKey: "sk-not-a-jwt"}); got != "" {
		t.Errorf("planType = %q, want empty for claim-less accounts", got)
	}
	connData := &chat.ConnectionData{APIKey: codexplanTestToken("")}
	if got := planType(connData); got != "" {
		t.Errorf("planType = %q, want empty when the auth block carries no plan", got)
	}
}

func TestDecodeOpenAIAuthClaimsGarbage(t *testing.T) {
	for _, token := range []string{"", "not-a-jwt", "a.b", "h.####.s"} {
		if got := codexplan.AuthClaims(token); len(got) != 0 {
			t.Errorf("codexplan.AuthClaims(%q) = %v, want empty", token, got)
		}
	}
}
