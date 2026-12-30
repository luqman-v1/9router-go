package providers

import (
	"net/http"
	"testing"
)

// TestFreePiIsConversationOwnershipRefusal pins what the fallback layers may
// read as "this account is fine, the conversation is not": the shapes of the
// refusal, and nothing else. A false positive keeps a genuinely refused account
// in rotation; a false negative parks a healthy one.
func TestFreePiIsConversationOwnershipRefusal(t *testing.T) {
	const notice = "This conversation belongs to another free-pi account. Sharing or rotating accounts isn't allowed; use one account per person."

	tests := []struct {
		name       string
		statusCode int
		body       string
		want       bool
	}{
		{
			name:       "gateway envelope for a 200-body or streamed refusal",
			statusCode: http.StatusForbidden,
			body:       `{"error":{"message":"` + FreePiConversationOwnershipPrefix + `: ` + notice + `","type":"upstream_error","code":403}}`,
			want:       true,
		},
		{
			name:       "upstream's own non-200 envelope",
			statusCode: http.StatusForbidden,
			body:       `{"code":"conversation_locked","message":"` + notice + `"}`,
			want:       true,
		},
		{
			name:       "the older user/session spelling",
			statusCode: http.StatusForbidden,
			body:       `{"detail":"This conversation belongs to another user/session. Account rotation is not allowed."}`,
			want:       true,
		},
		{
			name:       "another status keeps the ordinary lock",
			statusCode: http.StatusTooManyRequests,
			body:       `{"error":{"message":"` + FreePiConversationOwnershipPrefix + `: ` + notice + `"}}`,
			want:       false,
		},
		{
			name:       "an account-level 403 is not an ownership refusal",
			statusCode: http.StatusForbidden,
			body:       `{"error":{"code":"ads_not_showing","message":"Ads aren't showing for this account."}}`,
			want:       false,
		},
		{
			name:       "a 403 that only mentions a conversation",
			statusCode: http.StatusForbidden,
			body:       `{"error":{"message":"This conversation is too long for the model."}}`,
			want:       false,
		},
		{
			name:       "a non-JSON body",
			statusCode: http.StatusForbidden,
			body:       `<html>Forbidden</html>`,
			want:       false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := FreePiIsConversationOwnershipRefusal(tt.statusCode, []byte(tt.body)); got != tt.want {
				t.Errorf("FreePiIsConversationOwnershipRefusal(%d, %s) = %v, want %v", tt.statusCode, tt.body, got, tt.want)
			}
		})
	}
}
