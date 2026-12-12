package chat

import (
	"context"
	"net/http"
	"strconv"
	"testing"

	"9router/proxy/internal/db"
)

// TestComboLockRetryable_FreePiOwnershipRefusalDoesNotLock is the regression
// test for a healthy free-pi account being parked by a conversation it could
// not serve. When free-pi refuses a continued conversation because another
// account opened it, the refusal is about the CONVERSATION: the credential is
// fine and this account still serves a new conversation.
//
// The refusal reaches this lock path as a 403, the generic 403 rule parked the
// account for two minutes, and every later turn of the refused conversation
// parked it again. With one account out of quota and the second one parked,
// the provider was down for conversations the second account could serve.
func TestComboLockRetryable_FreePiOwnershipRefusalDoesNotLock(t *testing.T) {
	const model = "particle"
	const notice = "This conversation belongs to another free-pi account. Sharing or rotating accounts isn't allowed; use one account per person."

	tests := []struct {
		name       string
		body       string
		wantParked bool
	}{
		{
			name: "200-body or streamed refusal after a failed recovery",
			body: `{"error":{"message":"free-pi refused the request: this conversation belongs to another account: ` + notice + `","type":"upstream_error","code":403}}`,
		},
		{
			name: "non-200 refusal in upstream prose",
			body: `{"error":{"message":"` + notice + `"}}`,
		},
		{
			name:       "an unrelated 403 still parks the account",
			body:       `{"error":{"code":"ads_not_showing","message":"Ads aren't showing for this account."}}`,
			wantParked: true,
		},
	}

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	dropSeededConn(t, database)

	repo := db.NewRepo(database)
	h := NewChatHandler(repo)

	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			connID := "conn-fp-" + strconv.Itoa(i)
			if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES (?, 'free-pi', 'oauth', 'Free-Pi Conn', 1, 1, '{"apiKey":"jwt"}', '2026-12-12T00:00:00Z', '2026-12-12T00:00:00Z')`, connID); err != nil {
				t.Fatalf("seed free-pi connection: %v", err)
			}

			var excludeIDs []string
			h.comboLockRetryable(ctx, &excludeIDs, connID, "free-pi", model, &upstreamError{
				StatusCode: http.StatusForbidden,
				Body:       []byte(tt.body),
			})

			if locked, _ := repo.IsConnectionModelLocked(ctx, connID, model); locked != tt.wantParked {
				t.Errorf("model locked = %v, want %v", locked, tt.wantParked)
			}
			var rawData string
			_ = database.QueryRow(`SELECT data FROM providerConnections WHERE id = ?`, connID).Scan(&rawData)
			if _, parked := db.ConnectionCooldownUntil(rawData); parked != tt.wantParked {
				t.Errorf("account cooldown set = %v, want %v", parked, tt.wantParked)
			}
			if len(excludeIDs) != 1 || excludeIDs[0] != connID {
				t.Errorf("excluded = %v, want [%s]: the account is still skipped for the rest of this pass", excludeIDs, connID)
			}
		})
	}
}
