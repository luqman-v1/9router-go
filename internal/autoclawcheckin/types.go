// Package autoclawcheckin is the manual AutoClaw daily sign-in claim
// (每日签到): one operator-triggered claim per account from the Quota
// Tracker, with no background loop making periodic calls to the vendor.
// It ports the contract of the installed AutoClaw desktop client
// (v2.7.1, dist/main.cjs class jEt + Dlo): read the check-in card
// (GET /asset-operation/api/v1/checkin/card), and when the card says today
// is claimable, POST /asset-operation/api/v1/checkin/claim with a fresh
// client_request_id, then re-read the card for the settled state. The
// client also fires POST /userapi/v1/user-info on every login transition
// (subject authenticated), which is the daily-credits trigger behind the
// older claim; the claim asks for that too, best-effort, so both
// server-side grants are covered.
//
// The signed identity_gateway call itself lives in the dashboard handler,
// which already owns AutoClaw's signed client, token refresh and credential
// persistence; this package owns the outcome types, the per-account
// ledger and the connection-to-account mapping. AutoClaw is a single
// overseas site (autoglm-api.autoglm.ai); accounts never share one
// another's credentials.
package autoclawcheckin

import (
	"time"
)

// Outcome is the result of one account's check-in attempt. The names match
// the Qoder/MiniMax check-in packages so a dashboard can present them all
// the same way.
type Outcome string

const (
	OutcomeClaimed    Outcome = "claimed"
	OutcomeDone       Outcome = "done"
	OutcomeInactive   Outcome = "inactive"
	OutcomeIneligible Outcome = "ineligible"
	OutcomeFailed     Outcome = "failed"
)

// Result is one account's latest check-in state.
type Result struct {
	Outcome   Outcome   `json:"outcome"`
	Message   string    `json:"message,omitempty"`
	Credit    float64   `json:"credit,omitempty"`
	CheckedAt time.Time `json:"checkedAt"`
	Provider  string    `json:"provider"`
	Account   string    `json:"account"`
	AccountID string    `json:"accountId,omitempty"`
}

// Account is one AutoClaw credential eligible for check-in. Only OAuth
// connections qualify: the gateway's AutoClaw login stores an access token
// plus the refresh_token|device_id|app_key credential, and the check-in
// rides the same signed envelope as the rest of the account API.
type Account struct {
	Provider string // always "autoclaw"
	ID       string // connection id, stable ledger key
	Name     string // display name
	Token    string // stored access token
	DeviceID string // providerSpecificData.deviceId, else the credential's part
	AppKey   string // credential's third part; empty means the client constant
}
