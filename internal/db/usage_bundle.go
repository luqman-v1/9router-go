package db

import (
	"context"
	"fmt"
	"time"
)

// UsageBundleWrite is one request's row writes. The request's usageHistory row
// and its requestDetails row are written together, in one transaction: today
// each is its own auto-committed statement, so every logged request pays two
// prepares, two commits and two round-trips through the pool, and a crash
// between them leaves a history row with no detail beside it.
//
// Detail may be nil: request-detail logging is a settings decision, so most
// requests in a logs-off deployment write only the history row and pay nothing
// extra for the bundle.
type UsageBundleWrite struct {
	Provider       string
	Model          string
	ConnectionID   string
	APIKey         string
	Endpoint       string
	PromptTokens   int
	CompletionTkns int
	Cost           float64
	Status         string
	TotalTokens    int
	Meta           string
	TokensJSON     string
	ClientKey      string
	// Tags is the comma-joined normalized tag set the request was answered
	// under (#2716): the tag-dimension half of the budget read matches on it.
	// Empty for a request with no tags, which every pre-feature row carries.
	Tags string
	// SessionTag is the client's per-run cost tag (#2712), the verbatim value
	// of the x-omniroute-session-id header. Empty for an untagged request,
	// which every pre-feature row carries.
	SessionTag string
	// Session is the request's agent-session contribution (#2710). When set,
	// the counters upsert inside THIS transaction, so a usage row and its
	// session aggregates always move together. Nil for callers that have no
	// session attribution (migrations, fixtures).
	Session *AgentSessionUpsert
	// Spam is the request's per-request spam capture row (issue #2661). When
	// set, it inserts INSIDE this transaction, so a usage row and its capture
	// row always move together. Nil for callers with no client attribution
	// (migrations, fixtures, requests that bypassed the capture middleware).
	Spam     *SpamRequestInsert
	DetailID string
	// DetailData is the marshaled row as bytes, not a string: the caller's
	// json.Marshal returns a buffer nobody else touches, and converting it to a
	// string copied the whole row — 4.51MB of the request path in the measured
	// rig, and more in production where a detail row carries its ~20KB payload.
	// The statement casts it back to text, so the column's storage type is
	// unchanged; see TestWriteUsageBundleStoresTextNotBlob.
	DetailData []byte
}

// WriteUsageBundle lands the request's history and detail rows in one
// transaction. One prepare-set and one commit instead of two, and the two rows
// are atomic: either a request appears in both tables or in neither.
//
// The per-statement error messages are preserved verbatim, because operators'
// log greps and the alerting rules match on them.
func (r *Repo) WriteUsageBundle(b UsageBundleWrite) error {
	tx, err := r.db.Begin()
	if err != nil {
		return fmt.Errorf("begin usage bundle: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	timestamp := time.Now().UTC().Format(time.RFC3339)
	if _, err := tx.Exec(
		`INSERT INTO usageHistory (timestamp, provider, model, connectionId, apiKey, clientKey, endpoint, promptTokens, completionTokens, cost, status, tokens, meta, tags, sessionTag)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		timestamp, b.Provider, b.Model, b.ConnectionID, b.APIKey, b.ClientKey, b.Endpoint,
		b.PromptTokens, b.CompletionTkns, b.Cost, b.Status, b.TokensJSON, b.Meta, b.Tags, b.SessionTag,
	); err != nil {
		return fmt.Errorf("insert usage history: %w", err)
	}

	if b.Session != nil {
		if err := recordAgentSessionTx(context.Background(), tx, *b.Session); err != nil {
			return fmt.Errorf("insert agent session: %w", err)
		}
	}

	if b.Spam != nil {
		if err := InsertSpamRequestTx(context.Background(), tx, *b.Spam); err != nil {
			return fmt.Errorf("insert spam request: %w", err)
		}
	}

	if b.DetailID != "" {
		detailTS := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
		if _, err := tx.Exec(
			// CAST is load-bearing: a []byte bound directly lands as
			// typeof(data)='blob' and stops comparing equal to a string, which
			// would break every WHERE data = ? the dashboard runs.
			`INSERT INTO requestDetails (id, timestamp, provider, model, connectionId, status, data) VALUES (?, ?, ?, ?, ?, ?, CAST(? AS TEXT)) ON CONFLICT(id) DO NOTHING`,
			b.DetailID, detailTS, b.Provider, b.Model, b.ConnectionID, b.Status, b.DetailData,
		); err != nil {
			return fmt.Errorf("insert request detail %s: %w", b.DetailID, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit usage bundle: %w", err)
	}
	committed = true
	return nil
}
