package oauth

import (
	"context"
	"fmt"
	"strings"
	"time"

	"9router/proxy/internal/proxy/cursorsession"
)

func init() {
	Register("cursor", refreshCursor)
}

// Cursor session refresh (upstream decolua/9router 0518d09,
// open-sse/utils/cursorSession.js refreshCursorSession): Cursor 3.34 binds
// the refresh token to a P-256 DPoP key kept in the connection's
// providerSpecificData, and redeems session_rt_ tokens at
// https://api2.cursor.sh/oauth/token. The DPoP proof rides the DPoP header;
// the request itself carries no bearer. The lane shares this code path.
//
// The dpopJwk is stored as a JSON string because refreshers receive
// providerSpecificData flattened to strings (oauth.StringMap drops
// non-string values).
func refreshCursor(ctx context.Context, p *Params) (*TokenResult, error) {
	if p.RefreshToken == "" {
		return nil, fmt.Errorf("cursor refresh has no refresh token")
	}
	if !strings.HasPrefix(p.RefreshToken, "session_rt_") {
		return nil, fmt.Errorf("cursor refresh token is not a session_rt_ token")
	}
	dpopJWK := p.ProviderSpecificData["dpopJwk"]
	if dpopJWK == "" {
		return nil, fmt.Errorf("cursor connection has no dpopJwk; re-import the Cursor IDE session")
	}
	refreshed, err := cursorsession.Refresh(ctx, p.Client, p.RefreshToken, dpopJWK, time.Now())
	if err != nil {
		return nil, err
	}
	if refreshed == nil || refreshed.AccessToken == "" {
		return nil, fmt.Errorf("cursor session refresh returned no token")
	}
	out := &TokenResult{
		AccessToken:  refreshed.AccessToken,
		RefreshToken: refreshed.RefreshToken,
		ExpiresIn:    refreshed.ExpiresIn,
	}
	if out.ExpiresIn <= 0 {
		// Cursor's tokens are long-lived; a zero expiry would stamp
		// expiresAt=now and re-select this row on every background tick.
		out.ExpiresIn = int((24 * time.Hour).Seconds())
	}
	return out, nil
}
