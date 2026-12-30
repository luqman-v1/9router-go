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
