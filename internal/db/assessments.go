package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	json "encoding/json/v2"

	"9router/proxy/internal/assessment"
)

// Persistence for the connection assessment engine (issue #2683, OmniRoute
// src/domain/assessment): one model_assessments row per provider/model pair.
// All statements are portable SQL — no INSERT OR IGNORE, timestamps computed
// in Go — so the same code runs on SQLite and PostgreSQL. Unmeasured fields
// read and write NULL: the contract never guesses them.

// assessmentColumns is the SELECT list every assessment read uses, in
// ModelAssessment field order.
const assessmentColumns = `id, model_id, provider_id, status, latency_p50, latency_p95,
	success_rate, supports_vision, supports_tool_call, supports_streaming,
	supports_structured_output, max_context_window, max_output_tokens,
	categories, fitness_scores, tier, last_tested, last_error,
	consecutive_fails, probe_count, created_at, updated_at`

const assessmentUpsert = `INSERT INTO model_assessments (` + assessmentColumns + `)
	VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
	ON CONFLICT(id) DO UPDATE SET
		model_id=excluded.model_id, provider_id=excluded.provider_id,
		status=excluded.status, latency_p50=excluded.latency_p50,
		latency_p95=excluded.latency_p95, success_rate=excluded.success_rate,
		supports_vision=excluded.supports_vision, supports_tool_call=excluded.supports_tool_call,
		supports_streaming=excluded.supports_streaming,
		supports_structured_output=excluded.supports_structured_output,
		max_context_window=excluded.max_context_window,
		max_output_tokens=excluded.max_output_tokens,
		categories=excluded.categories, fitness_scores=excluded.fitness_scores,
		tier=excluded.tier, last_tested=excluded.last_tested,
		last_error=excluded.last_error, consecutive_fails=excluded.consecutive_fails,
		probe_count=excluded.probe_count, created_at=excluded.created_at,
		updated_at=excluded.updated_at`

func marshalJSONColumn(v any, empty string) string {
	encoded, err := json.Marshal(v)
	if err != nil {
		return empty
	}
	return string(encoded)
}

func assessmentArgs(a assessment.ModelAssessment) []any {
	return []any{
		a.ID, a.ModelID, a.ProviderID, string(a.Status),
		a.LatencyP50, a.LatencyP95, a.SuccessRate,
		boolToInt(a.SupportsVision), boolToInt(a.SupportsToolCall),
		boolToInt(a.SupportsStreaming), boolToInt(a.SupportsStructuredOutput),
		a.MaxContextWindow, a.MaxOutputTokens,
		marshalJSONColumn(a.Categories, "[]"), marshalJSONColumn(a.FitnessScores, "{}"),
		string(a.Tier), a.LastTested, a.LastError,
		a.ConsecutiveFails, a.ProbeCount, a.CreatedAt, a.UpdatedAt,
	}
}

func scanAssessmentRow(row interface{ Scan(...any) error }) (*assessment.ModelAssessment, error) {
	var a assessment.ModelAssessment
	var status, tier string
	var categoriesRaw, fitnessRaw sql.NullString
	var supportsVision, supportsToolCall, supportsStreaming, supportsStructuredOutput sql.NullInt64
	var consecutiveFails, probeCount sql.NullInt64
	var successRate sql.NullFloat64
	err := row.Scan(
		&a.ID, &a.ModelID, &a.ProviderID, &status,
		&a.LatencyP50, &a.LatencyP95, &successRate,
		&supportsVision, &supportsToolCall, &supportsStreaming, &supportsStructuredOutput,
		&a.MaxContextWindow, &a.MaxOutputTokens,
		&categoriesRaw, &fitnessRaw, &tier,
		&a.LastTested, &a.LastError,
		&consecutiveFails, &probeCount, &a.CreatedAt, &a.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	a.Status = assessment.AssessmentStatus(status)
	a.Tier = assessment.ModelTier(tier)
	if successRate.Valid {
		a.SuccessRate = successRate.Float64
	}
	for _, pair := range []struct {
		raw sql.NullInt64
		dst *bool
	}{
		{supportsVision, &a.SupportsVision},
		{supportsToolCall, &a.SupportsToolCall},
		{supportsStreaming, &a.SupportsStreaming},
		{supportsStructuredOutput, &a.SupportsStructuredOutput},
	} {
		*pair.dst = pair.raw.Valid && pair.raw.Int64 != 0
	}
	if categoriesRaw.Valid && categoriesRaw.String != "" {
		_ = json.Unmarshal([]byte(categoriesRaw.String), &a.Categories)
	}
	if fitnessRaw.Valid && fitnessRaw.String != "" {
		_ = json.Unmarshal([]byte(fitnessRaw.String), &a.FitnessScores)
	}
	a.ConsecutiveFails = int(consecutiveFails.Int64)
	a.ProbeCount = int(probeCount.Int64)
	return &a, nil
}

// UpsertAssessment writes one assessment row, replacing any prior verdict for
// the same provider/model pair.
func (r *Repo) UpsertAssessment(ctx context.Context, a assessment.ModelAssessment) error {
	if _, err := r.db.ExecContext(ctx, assessmentUpsert, assessmentArgs(a)...); err != nil {
		return fmt.Errorf("upsert assessment %s: %w", a.ID, err)
	}
	return nil
}

// GetAssessment reads one pair's row, nil when it has never been assessed.
func (r *Repo) GetAssessment(ctx context.Context, provider, model string) (*assessment.ModelAssessment, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT `+assessmentColumns+` FROM model_assessments WHERE id = ?`, provider+"/"+model)
	a, err := scanAssessmentRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get assessment %s/%s: %w", provider, model, err)
	}
	return a, nil
}

// ListAssessments reads every stored assessment, id order.
func (r *Repo) ListAssessments(ctx context.Context) ([]assessment.ModelAssessment, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+assessmentColumns+` FROM model_assessments ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list assessments: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]assessment.ModelAssessment, 0, 8)
	for rows.Next() {
		a, err := scanAssessmentRow(rows)
		if err != nil {
			return nil, fmt.Errorf("scan assessment: %w", err)
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}
