package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"time"

	"9router/proxy/internal/browserlogin"
	"9router/proxy/internal/db"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
)

// ErrDeepSeekRenewalUnavailable means the renewal cannot run on this
// machine.
var ErrDeepSeekRenewalUnavailable = errors.New("this machine cannot run the DeepSeek renewal")

const deepSeekRenewalTimeout = 4 * time.Minute

var deepSeekRenewalOpen = browserlogin.RunDeepSeek

var deepSeekRenewalConn = func(repo *db.Repo, id string) (*models.ProviderConnection, error) {
	return repo.GetProviderConnectionByID(id)
}

// DeepSeekRenewalOutcome is what one renewal produced.
type DeepSeekRenewalOutcome struct {
	// Renewed reports whether a new credential was stored.
	Renewed bool

	// UserToken is the credential's API half, when the renewal produced one.
	UserToken string

	// Cookie is the credential's cookie half, when the renewal produced one.
	Cookie string
}

// RenewDeepSeekCredential renews one DeepSeek Web connection's credential
// and stores the result on the row.
//
// The browser is opened with a disposable profile and the profile is deleted
// on the way out, so nothing is left running that could rotate the session
// afterwards — the same reasoning as the Gemini Web flow.
//
// The stored credential is the site's own: the `userToken` the API
// authenticates with and the cookies the WAF reads. The cookies are sealed
// with the rest of the credential by the repository.
func RenewDeepSeekCredential(ctx context.Context, repo *db.Repo, connectionID string) (*DeepSeekRenewalOutcome, error) {
	if repo == nil {
		return nil, errors.New("renew the DeepSeek credential: no database")
	}
	conn, err := deepSeekRenewalConn(repo, connectionID)
	if err != nil {
		return nil, fmt.Errorf("renew the DeepSeek credential: read the connection: %w", err)
	}
	if conn == nil {
		return nil, fmt.Errorf("renew the DeepSeek credential: no connection %q", connectionID)
	}
	if conn.Provider != "deepseek-web" {
		return nil, fmt.Errorf("renew the DeepSeek credential: %q is a %q connection", connectionID, conn.Provider)
	}

	renewCtx, cancel := context.WithTimeout(ctx, deepSeekRenewalTimeout)
	defer cancel()

	result, err := deepSeekRenewalOpen(renewCtx)
	if err != nil {
		return nil, fmt.Errorf("renew the DeepSeek credential: %w", err)
	}
	if result == nil || result.UserToken == "" {
		return nil, errors.New("renew the DeepSeek credential: the browser produced no userToken")
	}

	if err := deepSeekStoreCredential(ctx, repo, conn, result); err != nil {
		return nil, err
	}
	log.Info("deepseek-web", "renewed the credential", "conn", connectionID)
	return &DeepSeekRenewalOutcome{
		Renewed:   true,
		UserToken: result.UserToken,
		Cookie:    result.CookieHeader,
	}, nil
}

func deepSeekStoreCredential(ctx context.Context, repo *db.Repo, conn *models.ProviderConnection, result *browserlogin.DeepSeekResult) error {
	raw := map[string]any{}
	if conn.Data != "" {
		if err := json.Unmarshal([]byte(conn.Data), &raw); err != nil {
			return fmt.Errorf("renew the DeepSeek credential: read the connection's data: %w", err)
		}
	}
	if raw == nil {
		raw = map[string]any{}
	}

	raw["apiKey"] = result.UserToken
	providerData, _ := raw["providerSpecificData"].(map[string]any)
	if providerData == nil {
		providerData = map[string]any{}
	}
	if result.CookieHeader != "" {
		providerData["deepSeekCookie"] = result.CookieHeader
	}
	raw["providerSpecificData"] = providerData

	encoded, err := json.Marshal(raw)
	if err != nil {
		return fmt.Errorf("renew the DeepSeek credential: encode the new credential: %w", err)
	}
	if err := repo.UpdateConnectionData(ctx, conn.ID, string(encoded)); err != nil {
		return fmt.Errorf("renew the DeepSeek credential: store the new credential: %w", err)
	}
	// The old credential was what got the account parked; a renewal that left
	// the park in place would keep the freshly authenticated row out of
	// rotation for the rest of the old cooldown.
	if err := repo.ClearConnectionRateLimit(ctx, conn.ID); err != nil {
		return fmt.Errorf("renew the DeepSeek credential: clear the old cooldown: %w", err)
	}
	if err := repo.ClearConnectionModelLocks(ctx, conn.ID); err != nil {
		return fmt.Errorf("renew the DeepSeek credential: clear the old model locks: %w", err)
	}
	return nil
}
