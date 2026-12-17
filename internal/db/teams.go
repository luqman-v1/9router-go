package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"9router/proxy/internal/budget"

	"github.com/google/uuid"
)

// Teams with shared budgets and per-key billing history (issue #2676), ported
// from OmniRoute src/lib/db/teams.ts (migration 215). Membership is the open
// binding in api_key_billing_team_history — the row with valid_to IS NULL —
// so a reassignment writes history instead of overwriting it, and spend
// attribution stays correct across reassignments. There is deliberately no
// team_id column on apiKeys to fall out of step with these rows.
//
// All timestamps in these tables are millisecond ISO strings (upstream's
// toISOString shape). The usage ledger is second-precision RFC3339, so every
// floor/ceiling handed to a ledger query is parsed and reformatted to the
// ledger's own shape first — string comparison between the two precisions
// would misorder the fractional-second forms.

// Team status values.
const (
	TeamStatusActive   = "active"
	TeamStatusArchived = "archived"
)

// Team budget durations. Only these three are accepted, matching upstream.
const (
	TeamDuration1d  = "1d"
	TeamDuration7d  = "7d"
	TeamDuration30d = "30d"
)

// teamBudgetDurationMillis maps a duration to its window length. The zero
// value is not in the map, which is how invalid durations are rejected.
var teamBudgetDurationMillis = map[string]int64{
	TeamDuration1d:  24 * 60 * 60 * 1000,
	TeamDuration7d:  7 * 24 * 60 * 60 * 1000,
	TeamDuration30d: 30 * 24 * 60 * 60 * 1000,
}

// maxTeamNameLength is upstream's name cap.
const maxTeamNameLength = 200

// Sentinel errors the dashboard maps to status codes. ErrConcurrentAssignment
// is the retryable conflict: a loser of an assignment race must re-read and
// retry, never overwrite.
var (
	ErrTeamNotFound         = errors.New("team not found")
	ErrTeamArchived         = errors.New("team is archived")
	ErrTeamNameExists       = errors.New("team name already exists")
	ErrKeyNotFound          = errors.New("api key not found")
	ErrTeamMemberNotFound   = errors.New("active team assignment not found")
	ErrConcurrentAssignment = errors.New("api key billing team changed concurrently; retry the assignment")
	ErrInvalidTeam          = errors.New("invalid team")
)

// Team is one row of teams.
type Team struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Description  string   `json:"description"`
	Status       string   `json:"status"`
	MaxBudgetUsd *float64 `json:"maxBudgetUsd"`
	// BudgetDuration is "", nil-pointer means unset; "1d", "7d" or "30d".
	BudgetDuration *string `json:"budgetDuration"`
	BudgetResetAt  *string `json:"budgetResetAt"`
	CreatedAt      string  `json:"createdAt"`
	UpdatedAt      string  `json:"updatedAt"`
	ArchivedAt     *string `json:"archivedAt"`
}

// TeamUpdate is a PATCH payload. Nil fields are left untouched. A Go pointer
// cannot tell a JSON null from an absent field and upstream's rule treats
// them differently (absent = keep, null = replace with nothing), so each
// budget field carries its own presence flag from the handler's decode:
// present-and-nil overrides the stored value with nothing, absent merges
// from the stored row — which is how editing one field of a live budget
// keeps the other.
type TeamUpdate struct {
	Name                  *string
	Description           *string
	MaxBudgetUsdPresent   bool
	MaxBudgetUsd          *float64
	BudgetDurationPresent bool
	BudgetDuration        *string
}

// ApiKeyBillingTeamHistory is one row of api_key_billing_team_history: the
// half-open [validFrom, validTo) interval a key was billed to a team. A nil
// ValidTo is the open binding — the key's current team.
type ApiKeyBillingTeamHistory struct {
	ID        string  `json:"id"`
	ApiKeyID  string  `json:"apiKeyId"`
	TeamID    string  `json:"teamId"`
	ValidFrom string  `json:"validFrom"`
	ValidTo   *string `json:"validTo"`
	CreatedAt string  `json:"createdAt"`
}

// TeamMember is one open binding of a team, joined to the key's name.
type TeamMember struct {
	ApiKeyID   string `json:"apiKeyId"`
	ApiKeyName string `json:"apiKeyName"`
	AssignedAt string `json:"assignedAt"`
}

// TeamKeyOption is the management projection behind the assignment UI: every
// key with the team it currently bills to. It never selects credential
// columns.
type TeamKeyOption struct {
	ID       string  `json:"id"`
	Name     *string `json:"name"`
	TeamID   *string `json:"teamId"`
	TeamName *string `json:"teamName"`
}

// teamColumns is the single column list shared by every team read and write
// so a scan and its SELECT can never drift apart.
const teamColumns = `id, name, description, status, max_budget_usd, budget_duration, budget_reset_at, created_at, updated_at, archived_at`

// teamColumnsQualified prefixes every team column with an alias, for the
// joined read where history and teams share column names (id, created_at) —
// an unqualified name is ambiguous there on both engines.
func teamColumnsQualified(alias string) string {
	cols := strings.Split(teamColumns, ", ")
	for i, c := range cols {
		cols[i] = alias + "." + c
	}
	return strings.Join(cols, ", ")
}

// billingColumns is the same for api_key_billing_team_history.
const billingColumns = `id, api_key_id, team_id, valid_from, valid_to, created_at`

// teamNow is the clock every team write stamps: millisecond ISO, UTC.
func teamNow() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
}

// validateTeamName trims and bounds-checks a team name.
func validateTeamName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", fmt.Errorf("%w: name is required", ErrInvalidTeam)
	}
	if len(name) > maxTeamNameLength {
		return "", fmt.Errorf("%w: name must be at most %d characters", ErrInvalidTeam, maxTeamNameLength)
	}
	return name, nil
}

// normalizeTeamBudget applies upstream's budget rule: a budget is either
// fully set (amount > 0 AND a known duration, reset minted from now) or fully
// absent (all three fields cleared). One-sided input is an error.
func normalizeTeamBudget(maxBudgetUsd *float64, budgetDuration *string, now time.Time) (*float64, *string, *string, error) {
	hasAmount := maxBudgetUsd != nil
	hasDuration := budgetDuration != nil && *budgetDuration != ""
	if !hasAmount && !hasDuration {
		return nil, nil, nil, nil
	}
	if !hasAmount || !hasDuration {
		if !hasAmount {
			return nil, nil, nil, fmt.Errorf("%w: maxBudgetUsd must be greater than zero", ErrInvalidTeam)
		}
		return nil, nil, nil, fmt.Errorf("%w: budgetDuration must be one of 1d, 7d, or 30d", ErrInvalidTeam)
	}
	if *maxBudgetUsd <= 0 || math.IsNaN(*maxBudgetUsd) || math.IsInf(*maxBudgetUsd, 0) {
		return nil, nil, nil, fmt.Errorf("%w: maxBudgetUsd must be greater than zero", ErrInvalidTeam)
	}
	d := *budgetDuration
	if _, ok := teamBudgetDurationMillis[d]; !ok {
		return nil, nil, nil, fmt.Errorf("%w: budgetDuration must be one of 1d, 7d, or 30d", ErrInvalidTeam)
	}
	amount := *maxBudgetUsd
	reset := now.Add(time.Duration(teamBudgetDurationMillis[d]) * time.Millisecond).UTC().Format("2006-01-02T15:04:05.000Z")
	return &amount, &d, &reset, nil
}

func scanTeam(s interface{ Scan(...any) error }) (*Team, error) {
	var t Team
	var maxBudget sql.NullFloat64
	var duration, reset, archived sql.NullString
	err := s.Scan(&t.ID, &t.Name, &t.Description, &t.Status, &maxBudget, &duration, &reset, &t.CreatedAt, &t.UpdatedAt, &archived)
	if err != nil {
		return nil, err
	}
	if maxBudget.Valid {
		v := maxBudget.Float64
		t.MaxBudgetUsd = &v
	}
	if duration.Valid {
		v := duration.String
		t.BudgetDuration = &v
	}
	if reset.Valid {
		v := reset.String
		t.BudgetResetAt = &v
	}
	if archived.Valid {
		v := archived.String
		t.ArchivedAt = &v
	}
	return &t, nil
}

func scanBilling(s interface{ Scan(...any) error }) (*ApiKeyBillingTeamHistory, error) {
	var h ApiKeyBillingTeamHistory
	var validTo sql.NullString
	err := s.Scan(&h.ID, &h.ApiKeyID, &h.TeamID, &h.ValidFrom, &validTo, &h.CreatedAt)
	if err != nil {
		return nil, err
	}
	if validTo.Valid {
		v := validTo.String
		h.ValidTo = &v
	}
	return &h, nil
}

// isUniqueViolation reports whether an insert/update hit a unique index, on
// either engine (SQLite: "UNIQUE constraint failed", PG: "duplicate key").
func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint") || strings.Contains(msg, "duplicate key")
}

// CreateTeam inserts a team. Name is NOCASE-unique across active and archived
// teams (the index both engines carry); the pre-check turns the common case
// into the sentinel error and the index closes the create race.
func (r *Repo) CreateTeam(t *Team) error {
	if t == nil {
		return fmt.Errorf("create team: nil team")
	}
	name, err := validateTeamName(t.Name)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	amount, duration, reset, err := normalizeTeamBudget(t.MaxBudgetUsd, t.BudgetDuration, now)
	if err != nil {
		return err
	}
	description := strings.TrimSpace(t.Description)
	stamped := now.Format("2006-01-02T15:04:05.000Z")

	var existing string
	err = r.db.QueryRowContext(context.Background(), `SELECT id FROM teams WHERE lower(name) = lower(?)`, name).Scan(&existing)
	if err == nil {
		return ErrTeamNameExists
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("create team: look up name: %w", err)
	}

	if t.ID == "" {
		t.ID = uuid.NewString()
	}
	t.Name = name
	t.Description = description
	t.Status = TeamStatusActive
	t.MaxBudgetUsd = amount
	t.BudgetDuration = duration
	t.BudgetResetAt = reset
	t.CreatedAt = stamped
	t.UpdatedAt = stamped
	t.ArchivedAt = nil

	_, err = r.db.ExecContext(context.Background(),
		`INSERT INTO teams (`+teamColumns+`)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.Name, t.Description, t.Status, t.MaxBudgetUsd, t.BudgetDuration, t.BudgetResetAt, t.CreatedAt, t.UpdatedAt, t.ArchivedAt,
	)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrTeamNameExists
		}
		return fmt.Errorf("create team %s: %w", t.ID, err)
	}
	return nil
}

// ListTeams returns teams ordered by creation. Archived teams are excluded
// unless includeArchived is set.
func (r *Repo) ListTeams(includeArchived bool) ([]*Team, error) {
	query := `SELECT ` + teamColumns + ` FROM teams`
	if !includeArchived {
		query += ` WHERE status = ?`
	}
	query += ` ORDER BY created_at ASC, id ASC`
	var rows *sql.Rows
	var err error
	if includeArchived {
		rows, err = r.db.QueryContext(context.Background(), query)
	} else {
		rows, err = r.db.QueryContext(context.Background(), query, TeamStatusActive)
	}
	if err != nil {
		return nil, fmt.Errorf("list teams: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*Team
	for rows.Next() {
		t, err := scanTeam(rows)
		if err != nil {
			return nil, fmt.Errorf("scan team: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list teams: %w", err)
	}
	return out, nil
}

// GetTeam fetches one team by id. A missing team is (nil, nil).
func (r *Repo) GetTeam(id string) (*Team, error) {
	row := r.db.QueryRowContext(context.Background(), `SELECT `+teamColumns+` FROM teams WHERE id = ?`, id)
	t, err := scanTeam(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get team %s: %w", id, err)
	}
	return t, nil
}

// UpdateTeam applies a PATCH. Archived teams cannot be updated. A live soft
// budget keeps its reset instant when the amount changes — editing the cap
// must not restart the rolling cadence; only a newly enabled budget mints a
// reset, and disabling clears all three budget fields together.
func (r *Repo) UpdateTeam(id string, u *TeamUpdate) (*Team, error) {
	if u == nil {
		return nil, fmt.Errorf("update team: nil update")
	}
	existing, err := r.GetTeam(id)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, ErrTeamNotFound
	}
	if existing.Status != TeamStatusActive {
		return nil, fmt.Errorf("%w: archived teams cannot be updated", ErrTeamArchived)
	}

	now := time.Now().UTC()
	stamped := now.Format("2006-01-02T15:04:05.000Z")
	name := existing.Name
	if u.Name != nil {
		name, err = validateTeamName(*u.Name)
		if err != nil {
			return nil, err
		}
		if !strings.EqualFold(name, existing.Name) {
			var other string
			err := r.db.QueryRowContext(context.Background(),
				`SELECT id FROM teams WHERE lower(name) = lower(?) AND id != ?`, name, id,
			).Scan(&other)
			if err == nil {
				return nil, ErrTeamNameExists
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return nil, fmt.Errorf("update team %s: look up name: %w", id, err)
			}
		}
	}
	description := existing.Description
	if u.Description != nil {
		description = strings.TrimSpace(*u.Description)
	}

	amount, duration, reset := existing.MaxBudgetUsd, existing.BudgetDuration, existing.BudgetResetAt
	if u.MaxBudgetUsdPresent || u.BudgetDurationPresent {
		mergedAmount := existing.MaxBudgetUsd
		if u.MaxBudgetUsdPresent {
			mergedAmount = u.MaxBudgetUsd
		}
		mergedDuration := existing.BudgetDuration
		if u.BudgetDurationPresent {
			mergedDuration = u.BudgetDuration
		}
		var err2 error
		amount, duration, reset, err2 = normalizeTeamBudget(mergedAmount, mergedDuration, now)
		if err2 != nil {
			return nil, err2
		}
		// Editing a live budget must not restart its cadence: keep the
		// existing reset when the budget was already live. A nil reset means
		// the budget is being newly enabled (or re-enabled after a clear),
		// so the freshly minted instant applies.
		if amount != nil && existing.BudgetResetAt != nil {
			reset = existing.BudgetResetAt
		}
	}

	if _, err := r.db.ExecContext(context.Background(),
		`UPDATE teams SET name = ?, description = ?, max_budget_usd = ?, budget_duration = ?, budget_reset_at = ?, updated_at = ?
		 WHERE id = ?`,
		name, description, amount, duration, reset, stamped, id,
	); err != nil {
		if isUniqueViolation(err) {
			return nil, ErrTeamNameExists
		}
		return nil, fmt.Errorf("update team %s: %w", id, err)
	}
	return r.GetTeam(id)
}

// ArchiveTeam marks a team archived and closes every open binding of it.
// Idempotent: archiving an archived team returns it unchanged. The close
// clamps a degenerate interval (a key assigned in the same millisecond the
// team is archived) to valid_from + 1ms so the interval stays non-empty
// instead of surfacing as a spurious failure of an administrative action.
func (r *Repo) ArchiveTeam(id string) (*Team, error) {
	existing, err := r.GetTeam(id)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, ErrTeamNotFound
	}
	if existing.Status == TeamStatusArchived {
		return existing, nil
	}
	when := teamNow()
	parsedWhen, err := time.Parse(time.RFC3339, when)
	if err != nil {
		return nil, fmt.Errorf("archive team %s: %w", id, err)
	}

	ctx := context.Background()
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("archive team %s: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()

	open, err := openBindingsForTeam(ctx, tx, id)
	if err != nil {
		return nil, fmt.Errorf("archive team %s: %w", id, err)
	}
	for _, b := range open {
		validTo := when
		if from, perr := time.Parse(time.RFC3339, b.validFrom); perr == nil && !parsedWhen.After(from) {
			validTo = from.Add(time.Millisecond).UTC().Format("2006-01-02T15:04:05.000Z")
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE api_key_billing_team_history SET valid_to = ? WHERE id = ? AND valid_to IS NULL`,
			validTo, b.id,
		); err != nil {
			return nil, fmt.Errorf("archive team %s: close binding: %w", id, err)
		}
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE teams SET status = ?, archived_at = ?, updated_at = ? WHERE id = ?`,
		TeamStatusArchived, when, when, id,
	); err != nil {
		return nil, fmt.Errorf("archive team %s: %w", id, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("archive team %s: %w", id, err)
	}
	return r.GetTeam(id)
}

// openBinding is one open row of the billing history: which key, since when.
type openBinding struct{ id, validFrom string }

// openBindingsForTeam reads the team's open bindings and closes the rows
// before returning, so the caller's writes on the same tx cannot deadlock a
// still-open cursor on a single connection.
func openBindingsForTeam(ctx context.Context, tx *sql.Tx, teamID string) ([]openBinding, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT id, valid_from FROM api_key_billing_team_history WHERE team_id = ? AND valid_to IS NULL`, teamID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var open []openBinding
	for rows.Next() {
		var b openBinding
		if err := rows.Scan(&b.id, &b.validFrom); err != nil {
			return nil, err
		}
		open = append(open, b)
	}
	return open, rows.Err()
}

// AssignApiKeyBillingTeam binds a key to a team, closing the key's previous
// open binding at the same instant. Idempotent for an already-bound key.
// expectedTeamID, when non-nil, is an optimistic-concurrency check: the
// caller asserts the key's current billing team, and a mismatch is the
// retryable ErrConcurrentAssignment rather than a silent overwrite. The
// one-open-binding-per-key unique index is the backstop for a true race.
func (r *Repo) AssignApiKeyBillingTeam(apiKeyID, teamID string, expectedTeamID *string) (*ApiKeyBillingTeamHistory, error) {
	ctx := context.Background()
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("assign billing team: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var status string
	err = tx.QueryRowContext(ctx, `SELECT status FROM teams WHERE id = ?`, teamID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrTeamNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("assign billing team: look up team: %w", err)
	}
	if status != TeamStatusActive {
		return nil, fmt.Errorf("%w: cannot assign an api key to an archived team", ErrTeamArchived)
	}
	var keyID string
	err = tx.QueryRowContext(ctx, `SELECT id FROM apiKeys WHERE id = ?`, apiKeyID).Scan(&keyID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrKeyNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("assign billing team: look up key: %w", err)
	}

	current, err := scanBilling(tx.QueryRowContext(ctx,
		`SELECT `+billingColumns+` FROM api_key_billing_team_history WHERE api_key_id = ? AND valid_to IS NULL`,
		apiKeyID,
	))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("assign billing team: read open binding: %w", err)
	}
	if expectedTeamID != nil && (current == nil || current.TeamID != *expectedTeamID) {
		return nil, ErrConcurrentAssignment
	}
	if current != nil && current.TeamID == teamID {
		return current, nil
	}

	when := teamNow()
	if current != nil {
		// An implicit wall-clock reassignment must not backdate history: if
		// the key's last closed binding ended after "now" (clock jitter
		// between writers), advance to that end instead of overlapping it.
		if latest, lerr := latestClosedBindingEnd(ctx, tx, apiKeyID); lerr != nil {
			return nil, lerr
		} else if latest != "" && when < latest {
			when = latest
		}
		if when <= current.ValidFrom {
			return nil, fmt.Errorf("%w: assignment time must be after the active assignment start", ErrInvalidTeam)
		}
		res, err := tx.ExecContext(ctx,
			`UPDATE api_key_billing_team_history SET valid_to = ? WHERE id = ? AND valid_to IS NULL`,
			when, current.ID,
		)
		if err != nil {
			return nil, fmt.Errorf("assign billing team: close previous binding: %w", err)
		}
		if n, nerr := res.RowsAffected(); nerr != nil || n != 1 {
			return nil, ErrConcurrentAssignment
		}
	}

	binding := &ApiKeyBillingTeamHistory{
		ID:        uuid.NewString(),
		ApiKeyID:  apiKeyID,
		TeamID:    teamID,
		ValidFrom: when,
		CreatedAt: when,
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO api_key_billing_team_history (`+billingColumns+`)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		binding.ID, binding.ApiKeyID, binding.TeamID, binding.ValidFrom, binding.ValidTo, binding.CreatedAt,
	); err != nil {
		return nil, mapBindingInsertError(err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("assign billing team: %w", err)
	}
	return binding, nil
}

// mapBindingInsertError converts an insert failure on the billing history
// table into the sentinel the API contract promises: a unique collision is a
// lost assignment race, reported as retryable — never a silent overwrite.
func mapBindingInsertError(err error) error {
	if isUniqueViolation(err) {
		return ErrConcurrentAssignment
	}
	return fmt.Errorf("assign billing team: insert binding: %w", err)
}

// latestClosedBindingEnd returns the newest valid_to among a key's closed
// bindings, or "" when none are closed yet.
func latestClosedBindingEnd(ctx context.Context, tx *sql.Tx, apiKeyID string) (string, error) {
	var latest sql.NullString
	if err := tx.QueryRowContext(ctx,
		`SELECT MAX(valid_to) FROM api_key_billing_team_history WHERE api_key_id = ? AND valid_to IS NOT NULL`,
		apiKeyID,
	).Scan(&latest); err != nil {
		return "", fmt.Errorf("assign billing team: read closed bindings: %w", err)
	}
	if !latest.Valid {
		return "", nil
	}
	return latest.String, nil
}

// UnassignApiKeyBillingTeam closes the key's open binding when it belongs to
// the named team and started no later than now. Reports whether a binding
// was closed; a binding that starts after "now" (clock skew) is left alone
// rather than closed into a negative interval.
func (r *Repo) UnassignApiKeyBillingTeam(apiKeyID, teamID string) (bool, error) {
	when := teamNow()
	res, err := r.db.ExecContext(context.Background(),
		`UPDATE api_key_billing_team_history SET valid_to = ?
		 WHERE api_key_id = ? AND team_id = ? AND valid_to IS NULL AND valid_from <= ?`,
		when, apiKeyID, teamID, when,
	)
	if err != nil {
		return false, fmt.Errorf("unassign billing team: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("unassign billing team: %w", err)
	}
	return n > 0, nil
}

// ListTeamMembers returns the team's open bindings joined to key names.
func (r *Repo) ListTeamMembers(teamID string) ([]*TeamMember, error) {
	rows, err := r.db.QueryContext(context.Background(),
		`SELECT b.api_key_id, COALESCE(k.name, ''), b.valid_from
		 FROM api_key_billing_team_history b
		 JOIN apiKeys k ON k.id = b.api_key_id
		 WHERE b.team_id = ? AND b.valid_to IS NULL
		 ORDER BY lower(COALESCE(k.name, '')), b.api_key_id`,
		teamID,
	)
	if err != nil {
		return nil, fmt.Errorf("list team members %s: %w", teamID, err)
	}
	defer func() { _ = rows.Close() }()
	var out []*TeamMember
	for rows.Next() {
		var m TeamMember
		if err := rows.Scan(&m.ApiKeyID, &m.ApiKeyName, &m.AssignedAt); err != nil {
			return nil, fmt.Errorf("scan team member: %w", err)
		}
		out = append(out, &m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list team members %s: %w", teamID, err)
	}
	return out, nil
}

// ListTeamKeyOptions is the management projection behind the assignment UI:
// every key with the active team it currently bills to. Never selects
// credential columns.
func (r *Repo) ListTeamKeyOptions() ([]*TeamKeyOption, error) {
	rows, err := r.db.QueryContext(context.Background(),
		`SELECT k.id, k.name, t.id, t.name
		 FROM apiKeys k
		 LEFT JOIN api_key_billing_team_history b ON b.api_key_id = k.id AND b.valid_to IS NULL
		 LEFT JOIN teams t ON t.id = b.team_id AND t.status = ?
		 ORDER BY lower(COALESCE(k.name, '')), k.id`,
		TeamStatusActive,
	)
	if err != nil {
		return nil, fmt.Errorf("list team key options: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*TeamKeyOption
	for rows.Next() {
		var o TeamKeyOption
		var name, teamID, teamName sql.NullString
		if err := rows.Scan(&o.ID, &name, &teamID, &teamName); err != nil {
			return nil, fmt.Errorf("scan team key option: %w", err)
		}
		if name.Valid {
			v := name.String
			o.Name = &v
		}
		if teamID.Valid {
			v := teamID.String
			o.TeamID = &v
		}
		if teamName.Valid {
			v := teamName.String
			o.TeamName = &v
		}
		out = append(out, &o)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list team key options: %w", err)
	}
	return out, nil
}

// ListApiKeyBillingHistory returns a key's full billing-team history, oldest
// first — the audit trail behind "which team paid for this key's spend".
func (r *Repo) ListApiKeyBillingHistory(apiKeyID string) ([]*ApiKeyBillingTeamHistory, error) {
	rows, err := r.db.QueryContext(context.Background(),
		`SELECT `+billingColumns+` FROM api_key_billing_team_history WHERE api_key_id = ? ORDER BY valid_from ASC, id ASC`,
		apiKeyID,
	)
	if err != nil {
		return nil, fmt.Errorf("list billing history %s: %w", apiKeyID, err)
	}
	defer func() { _ = rows.Close() }()
	var out []*ApiKeyBillingTeamHistory
	for rows.Next() {
		h, err := scanBilling(rows)
		if err != nil {
			return nil, fmt.Errorf("scan billing history: %w", err)
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list billing history %s: %w", apiKeyID, err)
	}
	return out, nil
}

// GetActiveBillingTeamForKey resolves the active team a key currently bills
// to, or nil when the key is unassigned or its team is archived.
func (r *Repo) GetActiveBillingTeamForKey(apiKeyID string) (*Team, error) {
	row := r.db.QueryRowContext(context.Background(),
		`SELECT `+teamColumnsQualified("t")+`
		 FROM api_key_billing_team_history b
		 JOIN teams t ON t.id = b.team_id
		 WHERE b.api_key_id = ? AND b.valid_to IS NULL AND t.status = ?`,
		apiKeyID, TeamStatusActive,
	)
	t, err := scanTeam(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get active billing team for key %s: %w", apiKeyID, err)
	}
	return t, nil
}

// AdvanceTeamBudgetWindow moves a team's reset instant forward by whole
// windows so the anchored cadence survives reads that happen long after the
// reset passed. The CAS on the old reset keeps two concurrent advancers from
// double-shifting; the loser re-reads the winner's row.
func (r *Repo) AdvanceTeamBudgetWindow(t *Team, now time.Time) (*Team, error) {
	if t == nil || t.MaxBudgetUsd == nil || t.BudgetDuration == nil || t.BudgetResetAt == nil {
		return t, nil
	}
	durMs, ok := teamBudgetDurationMillis[*t.BudgetDuration]
	if !ok {
		return t, fmt.Errorf("team budget window %s: unknown duration %q", t.ID, *t.BudgetDuration)
	}
	resetAt, err := time.Parse(time.RFC3339, *t.BudgetResetAt)
	if err != nil {
		return nil, fmt.Errorf("team budget window %s: invalid reset %q: %w", t.ID, *t.BudgetResetAt, err)
	}
	diff := now.UTC().UnixMilli() - resetAt.UTC().UnixMilli()
	// Go's integer division truncates toward zero, which would round a
	// future reset up to a whole elapsed window (trunc(-0.5) = 0 → a phantom
	// shift of 1); upstream's Math.floor rounds toward -∞, so a reset that
	// has not passed never moves. Reproduce the floor.
	shift := diff/durMs + 1
	if diff%durMs != 0 && diff < 0 {
		shift--
	}
	if shift <= 0 {
		return t, nil
	}
	nextReset := resetAt.Add(time.Duration(shift*durMs) * time.Millisecond).UTC().Format("2006-01-02T15:04:05.000Z")
	updated := now.UTC().Format("2006-01-02T15:04:05.000Z")
	res, err := r.db.ExecContext(context.Background(),
		`UPDATE teams SET budget_reset_at = ?, updated_at = ? WHERE id = ? AND budget_reset_at = ?`,
		nextReset, updated, t.ID, *t.BudgetResetAt,
	)
	if err != nil {
		return nil, fmt.Errorf("team budget window %s: %w", t.ID, err)
	}
	if n, nerr := res.RowsAffected(); nerr != nil || n != 1 {
		return r.GetTeam(t.ID)
	}
	next := *t
	r2 := nextReset
	t2 := updated
	next.BudgetResetAt = &r2
	next.UpdatedAt = t2
	return &next, nil
}

// teamWindowBounds parses the window floor/ceiling into the ledger's own
// second-precision RFC3339 shape. A millisecond ISO bound compared as a
// string against a second-precision ledger timestamp would misorder the
// fractional-second form, so the conversion happens here, once.
func teamWindowBounds(since, until string) (string, string, error) {
	s, err := time.Parse(time.RFC3339, since)
	if err != nil {
		return "", "", fmt.Errorf("team spend: invalid window start %q: %w", since, err)
	}
	u, err := time.Parse(time.RFC3339, until)
	if err != nil {
		return "", "", fmt.Errorf("team spend: invalid window end %q: %w", until, err)
	}
	return s.UTC().Format(time.RFC3339), u.UTC().Format(time.RFC3339), nil
}

// SpendForTeamSince sums the ledger spend of every binding of the team that
// overlaps [since, until), each bounded to the interval it was actually the
// billing team for. That per-binding bound is the attribution rule: a key
// reassigned mid-window contributes its earlier rows to the old team and its
// later rows to the new one, with no snapshot column on the ledger. The cost
// expression is the engine-portable one budgetSpendQuery uses.
func (r *Repo) SpendForTeamSince(ctx context.Context, teamID, since, until string) (budget.Spend, error) {
	if r == nil || r.db == nil || teamID == "" {
		return budget.Spend{}, nil
	}
	floorSince, ceilUntil, err := teamWindowBounds(since, until)
	if err != nil {
		return budget.Spend{}, err
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT b.valid_from, COALESCE(b.valid_to, ''), COALESCE(k.key, '')
		 FROM api_key_billing_team_history b
		 JOIN apiKeys k ON k.id = b.api_key_id
		 WHERE b.team_id = ? AND b.valid_from < ? AND (b.valid_to IS NULL OR b.valid_to > ?)`,
		teamID, ceilUntil, floorSince,
	)
	if err != nil {
		return budget.Spend{}, fmt.Errorf("team spend %s: read bindings: %w", teamID, err)
	}
	defer func() { _ = rows.Close() }()

	type binding struct {
		validFrom, validTo, key string
	}
	var bindings []binding
	for rows.Next() {
		var b binding
		if err := rows.Scan(&b.validFrom, &b.validTo, &b.key); err != nil {
			return budget.Spend{}, fmt.Errorf("team spend %s: scan binding: %w", teamID, err)
		}
		bindings = append(bindings, b)
	}
	if err := rows.Err(); err != nil {
		return budget.Spend{}, fmt.Errorf("team spend %s: %w", teamID, err)
	}
	_ = rows.Close()

	var total budget.Spend
	for _, b := range bindings {
		if b.key == "" {
			continue
		}
		from, err := time.Parse(time.RFC3339, b.validFrom)
		if err != nil {
			return budget.Spend{}, fmt.Errorf("team spend %s: invalid binding start %q: %w", teamID, b.validFrom, err)
		}
		since2, err := time.Parse(time.RFC3339, since)
		if err != nil {
			return budget.Spend{}, fmt.Errorf("team spend %s: %w", teamID, err)
		}
		until2, err := time.Parse(time.RFC3339, until)
		if err != nil {
			return budget.Spend{}, fmt.Errorf("team spend %s: %w", teamID, err)
		}
		lo := since2
		if from.After(lo) {
			lo = from
		}
		hi := until2
		if b.validTo != "" {
			to, perr := time.Parse(time.RFC3339, b.validTo)
			if perr != nil {
				return budget.Spend{}, fmt.Errorf("team spend %s: invalid binding end %q: %w", teamID, b.validTo, perr)
			}
			if to.Before(hi) {
				hi = to
			}
		}
		if !lo.Before(hi) {
			continue
		}
		masked := budget.Masked(b.key)
		var s budget.Spend
		err = r.db.QueryRowContext(ctx,
			`SELECT
			   COALESCE(SUM(CAST(ROUND(COALESCE(cost, 0.0) * 1000000) AS INTEGER)), 0),
			   COALESCE(SUM(COALESCE(promptTokens,0) + COALESCE(completionTokens,0)), 0)
			 FROM usageHistory
			 WHERE timestamp >= ? AND timestamp < ?
			   AND (clientKey = ? OR apiKey = ? OR apiKey = ?)`,
			lo.UTC().Format(time.RFC3339), hi.UTC().Format(time.RFC3339), masked, b.key, masked,
		).Scan(&s.Micros, &s.Tokens)
		if err != nil {
			return budget.Spend{}, fmt.Errorf("team spend %s: %w", teamID, err)
		}
		total.Micros += s.Micros
		total.Tokens += s.Tokens
	}
	return total, nil
}
