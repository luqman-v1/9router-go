package codexquota

import (
	json "encoding/json/v2"
	"strings"
)

type wireWindow struct {
	UsedPercent *float64 `json:"used_percent"`
	PercentUsed *float64 `json:"percent_used"`
	ResetAt     any      `json:"reset_at"`
	ResetsAt    any      `json:"resets_at"`
	ResetAtAlt  any      `json:"resetAt"`
}

type wireRateLimit struct {
	LimitReached    *bool          `json:"limit_reached"`
	RateLimit       *wireRateLimit `json:"rate_limit"`
	PrimaryWindow   *wireWindow    `json:"primary_window"`
	Primary         *wireWindow    `json:"primary"`
	SecondaryWindow *wireWindow    `json:"secondary_window"`
	Secondary       *wireWindow    `json:"secondary"`
}

func (r *wireRateLimit) body() *wireRateLimit {
	if r == nil {
		return nil
	}
	if r.RateLimit != nil {
		return r.RateLimit
	}
	return r
}

// primary resolves the 5h window. Upstream checks the unwrapped body first
// and falls back to the outer snapshot, so both levels are consulted.
func (r *wireRateLimit) primary() *wireWindow {
	if r == nil {
		return nil
	}
	if b := r.body(); b != nil {
		if b.PrimaryWindow != nil {
			return b.PrimaryWindow
		}
		if b.Primary != nil {
			return b.Primary
		}
	}
	if r.PrimaryWindow != nil {
		return r.PrimaryWindow
	}
	return r.Primary
}

func (r *wireRateLimit) secondary() *wireWindow {
	if r == nil {
		return nil
	}
	if b := r.body(); b != nil {
		if b.SecondaryWindow != nil {
			return b.SecondaryWindow
		}
		if b.Secondary != nil {
			return b.Secondary
		}
	}
	if r.SecondaryWindow != nil {
		return r.SecondaryWindow
	}
	return r.Secondary
}

type wireUsage struct {
	PlanType string `json:"plan_type"`
	Summary  *struct {
		Plan string `json:"plan"`
	} `json:"summary"`
	RateLimit  *wireRateLimit            `json:"rate_limit"`
	RateLimits *wireRateLimit            `json:"rate_limits"`
	ByLimitID  map[string]*wireRateLimit `json:"rate_limits_by_limit_id"`

	CodeReviewRateLimit *wireRateLimit `json:"code_review_rate_limit"`
	ReviewRateLimit     *wireRateLimit `json:"review_rate_limit"`
	SparkRateLimit      *wireRateLimit `json:"spark_rate_limit"`
	Gpt53SparkRateLimit *wireRateLimit `json:"gpt_5_3_codex_spark_rate_limit"`

	AdditionalRateLimits []map[string]any `json:"additional_rate_limits"`

	ResetCredits *struct {
		AvailableCount any `json:"available_count"`
	} `json:"rate_limit_reset_credits"`
}

// mainRateLimit mirrors upstream's
// `data.rate_limit || data.rate_limits || data.rate_limits_by_limit_id?.codex || {}`.
func (u *wireUsage) mainRateLimit() *wireRateLimit {
	switch {
	case u.RateLimit != nil:
		return u.RateLimit
	case u.RateLimits != nil:
		return u.RateLimits
	case u.ByLimitID != nil && u.ByLimitID["codex"] != nil:
		return u.ByLimitID["codex"]
	}
	return nil
}

func (u *wireUsage) reviewRateLimit() *wireRateLimit {
	if u.CodeReviewRateLimit != nil {
		return u.CodeReviewRateLimit
	}
	if u.ReviewRateLimit != nil {
		return u.ReviewRateLimit
	}
	for _, key := range []string{"code_review", "codex_review", "review"} {
		if u.ByLimitID != nil && u.ByLimitID[key] != nil {
			return u.ByLimitID[key]
		}
	}
	return findAdditional(u.AdditionalRateLimits, func(id string) bool {
		return id == "code_review" || id == "codex_review" || id == "review" || strings.Contains(id, "review")
	})
}

func (u *wireUsage) sparkRateLimit() *wireRateLimit {
	if u.SparkRateLimit != nil {
		return u.SparkRateLimit
	}
	if u.Gpt53SparkRateLimit != nil {
		return u.Gpt53SparkRateLimit
	}
	for _, key := range []string{"gpt-5.3-codex-spark", "gpt_5_3_codex_spark", "spark"} {
		if u.ByLimitID != nil && u.ByLimitID[key] != nil {
			return u.ByLimitID[key]
		}
	}
	return findAdditional(u.AdditionalRateLimits, func(id string) bool {
		return strings.Contains(id, "spark") || strings.Contains(id, "5.3-codex-spark")
	})
}

func findAdditional(entries []map[string]any, match func(id string) bool) *wireRateLimit {
	for _, entry := range entries {
		id := strings.ToLower(firstStr(entry, "limit_name", "metered_feature", "id"))
		if match(id) {
			var rl wireRateLimit
			if err := json.Unmarshal(marshalEntry(entry), &rl); err != nil {
				continue
			}
			return &rl
		}
	}
	return nil
}

func firstStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func marshalEntry(entry map[string]any) []byte {
	b, err := json.Marshal(entry)
	if err != nil {
		return []byte("{}")
	}
	return b
}
