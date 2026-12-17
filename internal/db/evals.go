package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	json "encoding/json/v2"

	"github.com/google/uuid"
)

// Eval runner persistence (issue #2682): user-defined golden-set suites and
// one row per suite run. Builtin suites live in the binary
// (internal/handlers/dashboard/evals_builtin.go) and are never stored here, so
// a custom suite id can never shadow one — the dashboard handler refuses the
// builtin ids before this layer is reached.

// EvalMessage is one turn of a case's input.
type EvalMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// EvalCaseInput carries the chat-completions request fields a case sends.
type EvalCaseInput struct {
	Messages  []EvalMessage `json:"messages"`
	MaxTokens int           `json:"max_tokens,omitempty"`
}

// EvalCaseExpected is the match contract of one case. Strategy is one of
// exact | contains | regex | custom; custom is a runner-side concept (an
// in-process evaluator) and is rejected by SaveCustomEvalSuite, because a
// function reference cannot cross the API.
type EvalCaseExpected struct {
	Strategy string `json:"strategy"`
	Value    string `json:"value,omitempty"`
}

// EvalCase is one golden-set case: {id, name, model, input.messages, expected}.
type EvalCase struct {
	ID        string           `json:"id"`
	SuiteID   string           `json:"-"`
	SortOrder int              `json:"-"`
	Name      string           `json:"name"`
	Model     string           `json:"model,omitempty"`
	Input     EvalCaseInput    `json:"input"`
	Expected  EvalCaseExpected `json:"expected"`
	Tags      []string         `json:"tags,omitempty"`
	CreatedAt string           `json:"createdAt,omitempty"`
	UpdatedAt string           `json:"updatedAt,omitempty"`
}

// EvalSuite is one suite, builtin (Source "builtin", never persisted) or
// custom (Source "custom", persisted here).
type EvalSuite struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Description string     `json:"description,omitempty"`
	Source      string     `json:"source,omitempty"`
	Cases       []EvalCase `json:"cases"`
	CreatedAt   string     `json:"createdAt,omitempty"`
	UpdatedAt   string     `json:"updatedAt,omitempty"`
}

// EvalCaseResult is the verdict of one executed case.
type EvalCaseResult struct {
	CaseID        string `json:"caseId"`
	CaseName      string `json:"caseName"`
	Passed        bool   `json:"passed"`
	DurationMs    int64  `json:"durationMs"`
	Error         string `json:"error,omitempty"`
	ActualSnippet string `json:"actualSnippet,omitempty"`
}

// EvalRun is one persisted suite run with its denormalized summary.
type EvalRun struct {
	ID           string           `json:"id"`
	SuiteID      string           `json:"suiteId"`
	SuiteName    string           `json:"suiteName"`
	TargetType   string           `json:"targetType"`
	TargetID     string           `json:"targetId,omitempty"`
	TargetLabel  string           `json:"targetLabel"`
	APIKeyID     string           `json:"apiKeyId,omitempty"`
	PassRate     int              `json:"passRate"`
	Total        int              `json:"total"`
	Passed       int              `json:"passed"`
	Failed       int              `json:"failed"`
	AvgLatencyMs int              `json:"avgLatencyMs"`
	Results      []EvalCaseResult `json:"results"`
	CreatedAt    string           `json:"createdAt"`
}

// EvalCaseStrategyValues are the strategies a persisted case may carry.
var EvalCaseStrategyValues = []string{"exact", "contains", "regex"}

func ValidEvalCaseStrategy(s string) bool {
	for _, v := range EvalCaseStrategyValues {
		if s == v {
			return true
		}
	}
	return false
}

const evalSuiteColumns = `id, name, description, created_at, updated_at`
const evalCaseColumns = `id, suite_id, sort_order, name, model, input_json, expected_strategy, expected_value, tags_json, created_at, updated_at`
const evalRunColumns = `id, suite_id, suite_name, target_type, target_id, target_label, api_key_id, pass_rate, total, passed, failed, avg_latency_ms, results_json, created_at`

func scanEvalSuiteRow(s interface{ Scan(...any) error }) (*EvalSuite, error) {
	var su EvalSuite
	if err := s.Scan(&su.ID, &su.Name, &su.Description, &su.CreatedAt, &su.UpdatedAt); err != nil {
		return nil, err
	}
	return &su, nil
}

func scanEvalCaseRow(s interface{ Scan(...any) error }) (*EvalCase, error) {
	var (
		c        EvalCase
		inputRaw string
		tagsRaw  string
	)
	if err := s.Scan(&c.ID, &c.SuiteID, &c.SortOrder, &c.Name, &c.Model, &inputRaw,
		&c.Expected.Strategy, &c.Expected.Value, &tagsRaw, &c.CreatedAt, &c.UpdatedAt); err != nil {
		return nil, err
	}
	if inputRaw != "" {
		if err := json.Unmarshal([]byte(inputRaw), &c.Input); err != nil {
			return nil, fmt.Errorf("decode eval case %s input: %w", c.ID, err)
		}
	}
	if tagsRaw != "" && tagsRaw != "[]" {
		if err := json.Unmarshal([]byte(tagsRaw), &c.Tags); err != nil {
			return nil, fmt.Errorf("decode eval case %s tags: %w", c.ID, err)
		}
	}
	return &c, nil
}

func scanEvalRunRow(s interface{ Scan(...any) error }) (*EvalRun, error) {
	var (
		run         EvalRun
		resultsJSON string
	)
	if err := s.Scan(&run.ID, &run.SuiteID, &run.SuiteName, &run.TargetType, &run.TargetID,
		&run.TargetLabel, &run.APIKeyID, &run.PassRate, &run.Total, &run.Passed, &run.Failed,
		&run.AvgLatencyMs, &resultsJSON, &run.CreatedAt); err != nil {
		return nil, err
	}
	if resultsJSON != "" && resultsJSON != "[]" {
		if err := json.Unmarshal([]byte(resultsJSON), &run.Results); err != nil {
			return nil, fmt.Errorf("decode eval run %s results: %w", run.ID, err)
		}
	}
	return &run, nil
}

// validateEvalCases applies the shared case contract (the port of OmniRoute's
// evalCaseBuilderSchema): a case needs a name, at least one message, and a
// wire-executable strategy with a value. index is 1-based for the message.
func validateEvalCases(cases []EvalCase) error {
	if len(cases) == 0 {
		return fmt.Errorf("at least one eval case is required")
	}
	if len(cases) > 200 {
		return fmt.Errorf("a suite carries at most 200 cases")
	}
	for i := range cases {
		c := &cases[i]
		if strings.TrimSpace(c.Name) == "" {
			return fmt.Errorf("case %d is missing a name", i+1)
		}
		if len(c.Name) > 200 {
			return fmt.Errorf("case %d name is longer than 200 characters", i+1)
		}
		if len(c.Model) > 300 {
			return fmt.Errorf("case %d model is longer than 300 characters", i+1)
		}
		if len(c.Input.Messages) == 0 {
			return fmt.Errorf("case %d must include at least one message", i+1)
		}
		if len(c.Input.Messages) > 32 {
			return fmt.Errorf("case %d carries more than 32 messages", i+1)
		}
		for _, m := range c.Input.Messages {
			if strings.TrimSpace(m.Role) == "" || strings.TrimSpace(m.Content) == "" {
				return fmt.Errorf("case %d has a message with an empty role or content", i+1)
			}
			if len(m.Role) > 50 || len(m.Content) > 20000 {
				return fmt.Errorf("case %d has an oversized message", i+1)
			}
		}
		if c.Input.MaxTokens != 0 && (c.Input.MaxTokens < 1 || c.Input.MaxTokens > 8192) {
			return fmt.Errorf("case %d max_tokens is out of range 1..8192", i+1)
		}
		if !ValidEvalCaseStrategy(c.Expected.Strategy) {
			return fmt.Errorf("case %d strategy %q is not one of exact|contains|regex", i+1, c.Expected.Strategy)
		}
		if strings.TrimSpace(c.Expected.Value) == "" {
			return fmt.Errorf("case %d must include an expected value", i+1)
		}
		if len(c.Expected.Value) > 20000 {
			return fmt.Errorf("case %d expected value is longer than 20000 characters", i+1)
		}
		if len(c.Tags) > 20 {
			return fmt.Errorf("case %d carries more than 20 tags", i+1)
		}
		for _, tag := range c.Tags {
			if strings.TrimSpace(tag) == "" || len(tag) > 64 {
				return fmt.Errorf("case %d has an empty or oversized tag", i+1)
			}
		}
	}
	return nil
}

// SaveCustomEvalSuite inserts or updates a custom suite in one transaction:
// the suite row is upserted and the case rows are rewritten from the payload,
// so an update can never leave a stale case behind. Case ids are generated
// when absent. The caller owns the builtin-id shadow check.
func (r *Repo) SaveCustomEvalSuite(id, name, description string, cases []EvalCase) (*EvalSuite, error) {
	ctx := context.Background()
	id = strings.TrimSpace(id)
	name = strings.TrimSpace(name)
	if id == "" {
		id = uuid.NewString()
	}
	if name == "" {
		return nil, fmt.Errorf("suite name is required")
	}
	if len(name) > 200 {
		return nil, fmt.Errorf("suite name is longer than 200 characters")
	}
	if len(description) > 2000 {
		return nil, fmt.Errorf("suite description is longer than 2000 characters")
	}
	if err := validateEvalCases(cases); err != nil {
		return nil, err
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("save eval suite %s: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err = tx.ExecContext(ctx,
		`INSERT INTO eval_suites (id, name, description, created_at, updated_at) VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET name = excluded.name, description = excluded.description, updated_at = excluded.updated_at`,
		id, name, description, now, now,
	); err != nil {
		return nil, fmt.Errorf("save eval suite %s: %w", id, err)
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM eval_cases WHERE suite_id = ?`, id); err != nil {
		return nil, fmt.Errorf("save eval suite %s: %w", id, err)
	}
	for i := range cases {
		c := &cases[i]
		if strings.TrimSpace(c.ID) == "" {
			c.ID = uuid.NewString()
		} else {
			c.ID = strings.TrimSpace(c.ID)
		}
		c.SuiteID = id
		c.SortOrder = i
		inputJSON, err := json.Marshal(c.Input)
		if err != nil {
			return nil, fmt.Errorf("save eval suite %s: %w", id, err)
		}
		tagsJSON, err := json.Marshal(c.Tags)
		if err != nil {
			return nil, fmt.Errorf("save eval suite %s: %w", id, err)
		}
		if _, err = tx.ExecContext(ctx,
			`INSERT INTO eval_cases (`+evalCaseColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			c.ID, c.SuiteID, c.SortOrder, c.Name, c.Model, string(inputJSON),
			c.Expected.Strategy, c.Expected.Value, string(tagsJSON), now, now,
		); err != nil {
			return nil, fmt.Errorf("save eval suite %s: %w", id, err)
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, fmt.Errorf("save eval suite %s: %w", id, err)
	}

	return r.GetCustomEvalSuite(id)
}

// GetCustomEvalSuite reads one custom suite with its cases in suite order.
// (nil, nil) means the id is not a custom suite.
func (r *Repo) GetCustomEvalSuite(id string) (*EvalSuite, error) {
	ctx := context.Background()
	su, err := scanEvalSuiteRow(r.db.QueryRowContext(ctx,
		`SELECT `+evalSuiteColumns+` FROM eval_suites WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get eval suite %s: %w", id, err)
	}
	cases, err := r.listEvalCases(id)
	if err != nil {
		return nil, err
	}
	su.Source = "custom"
	su.Cases = cases
	return su, nil
}

// ListCustomEvalSuites reads every custom suite, newest update first.
func (r *Repo) ListCustomEvalSuites() ([]*EvalSuite, error) {
	ctx := context.Background()
	rows, err := r.db.QueryContext(ctx, `SELECT `+evalSuiteColumns+` FROM eval_suites ORDER BY updated_at DESC, created_at DESC`)
	if err != nil {
		return nil, fmt.Errorf("list eval suites: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []*EvalSuite
	for rows.Next() {
		su, err := scanEvalSuiteRow(rows)
		if err != nil {
			return nil, fmt.Errorf("scan eval suite: %w", err)
		}
		out = append(out, su)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list eval suites: %w", err)
	}
	for _, su := range out {
		cases, err := r.listEvalCases(su.ID)
		if err != nil {
			return nil, err
		}
		su.Source = "custom"
		su.Cases = cases
	}
	return out, nil
}

func (r *Repo) listEvalCases(suiteID string) ([]EvalCase, error) {
	ctx := context.Background()
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+evalCaseColumns+` FROM eval_cases WHERE suite_id = ? ORDER BY sort_order, created_at, id`, suiteID)
	if err != nil {
		return nil, fmt.Errorf("list eval cases %s: %w", suiteID, err)
	}
	defer func() { _ = rows.Close() }()

	var out []EvalCase
	for rows.Next() {
		c, err := scanEvalCaseRow(rows)
		if err != nil {
			return nil, fmt.Errorf("scan eval case: %w", err)
		}
		out = append(out, *c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list eval cases %s: %w", suiteID, err)
	}
	return out, nil
}

// DeleteCustomEvalSuite removes a suite and its cases; it reports whether the
// suite row existed.
func (r *Repo) DeleteCustomEvalSuite(id string) (bool, error) {
	ctx := context.Background()
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("delete eval suite %s: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err = tx.ExecContext(ctx, `DELETE FROM eval_cases WHERE suite_id = ?`, id); err != nil {
		return false, fmt.Errorf("delete eval suite %s: %w", id, err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM eval_suites WHERE id = ?`, id)
	if err != nil {
		return false, fmt.Errorf("delete eval suite %s: %w", id, err)
	}
	if err = tx.Commit(); err != nil {
		return false, fmt.Errorf("delete eval suite %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("delete eval suite %s: %w", id, err)
	}
	return n > 0, nil
}

// SaveEvalRun persists one suite run, stamping id and created_at when absent.
func (r *Repo) SaveEvalRun(run *EvalRun) error {
	ctx := context.Background()
	if run == nil {
		return fmt.Errorf("save eval run: nil run")
	}
	if run.ID == "" {
		run.ID = uuid.NewString()
	}
	if run.CreatedAt == "" {
		// RFC3339Nano: two runs land in one save-second often enough that a
		// second-precision timestamp cannot order the "newest run first" list.
		run.CreatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if run.TargetType == "" {
		run.TargetType = "suite-default"
	}
	resultsJSON, err := json.Marshal(run.Results)
	if err != nil {
		return fmt.Errorf("save eval run: %w", err)
	}
	if _, err := r.db.ExecContext(ctx,
		`INSERT INTO eval_runs (`+evalRunColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		run.ID, run.SuiteID, run.SuiteName, run.TargetType, run.TargetID, run.TargetLabel,
		run.APIKeyID, run.PassRate, run.Total, run.Passed, run.Failed, run.AvgLatencyMs,
		string(resultsJSON), run.CreatedAt,
	); err != nil {
		return fmt.Errorf("save eval run %s: %w", run.ID, err)
	}
	return nil
}

// ListEvalRuns reads the newest runs first, at most limit of them (bounded to
// 200 so a dashboard listing can never scan the whole table).
func (r *Repo) ListEvalRuns(limit int) ([]*EvalRun, error) {
	ctx := context.Background()
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+evalRunColumns+` FROM eval_runs ORDER BY created_at DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("list eval runs: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []*EvalRun
	for rows.Next() {
		run, err := scanEvalRunRow(rows)
		if err != nil {
			return nil, fmt.Errorf("scan eval run: %w", err)
		}
		out = append(out, run)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list eval runs: %w", err)
	}
	return out, nil
}
