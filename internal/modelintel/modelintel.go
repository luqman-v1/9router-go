// Package modelintel syncs the Arena AI leaderboard ELO ratings into the
// model_intelligence table and resolves them for ordering (issue #2678, port
// of OmniRoute src/lib/arenaEloSync.ts + src/lib/arenaEloHfSource.ts +
// open-sse/services/autoCombo/scoresAs.ts's matching rule).
//
// Resolution order: user overrides > synced arena ELO > built-in defaults.
// A model with no row keeps whatever ordering the gateway already produces —
// the scores are a tie-break behind the existing signals, never a gate.
//
// On by default; opt out via ARENA_ELO_SYNC_ENABLED=false (the background job
// registry's env gate). The kill switch only stops sync writes: reads at
// ordering time never consult it and requests are never blocked by it.
package modelintel

import (
	"context"
	"strings"
	"time"

	"9router/proxy/internal/db"
)

// Source is the source string every synced row carries.
const Source = db.IntelligenceSourceArenaElo

// SyncIntervalSecondsDefault is the periodic sync cadence OmniRoute runs
// (ARENA_ELO_SYNC_INTERVAL, 86400 s = daily).
const SyncIntervalSecondsDefault = 86400

// Intelligence expiry: 7 days after sync (OmniRoute EXPIRY_DAYS).
const expiryDays = 7

// SyncIntervalMs reads the configured interval in milliseconds, bounded to a
// positive value so a malformed env var reads as the daily default.
func SyncIntervalMs() int {
	const fallbackMs = SyncIntervalSecondsDefault * 1000
	seconds := envInt("ARENA_ELO_SYNC_INTERVAL", SyncIntervalSecondsDefault)
	if seconds <= 0 {
		return fallbackMs
	}
	return seconds * 1000
}

// envInt is declared in fetch.go beside the other env reads.

// ScoreIndex is the resolved intelligence snapshot one ordering window reads:
// leaderboard-name → score. Candidates match through MatchScore, which
// applies the bridging rule.
type ScoreIndex map[string]float64

// CategoryDefault is the task category ordering-time reads use: the text
// leaderboard's general fit, absent any per-request task type.
const CategoryDefault = "default"

// leaderboardCategoryTaskMap maps an Arena leaderboard category to the task
// categories its rows feed (OmniRoute CATEGORY_TASK_MAP). "vision" is
// intentionally skipped — it measures no text fitness.
var leaderboardCategoryTaskMap = map[string][]string{
	"text": {"default", "review", "documentation", "debugging"},
	"code": {"coding"},
}

// ArenaModelEntry is one model entry from a leaderboard feed.
type ArenaModelEntry struct {
	Rank    int     `json:"rank"`
	Model   string  `json:"model"`
	Vendor  string  `json:"vendor"`
	Score   float64 `json:"score"`
	CI      float64 `json:"ci"`
	Votes   int     `json:"votes"`
	License string  `json:"license"`
}

// ArenaLeaderboardData is one leaderboard: metadata plus its ranked entries.
type ArenaLeaderboardData struct {
	Meta struct {
		Leaderboard string `json:"leaderboard"`
		ModelCount  int    `json:"model_count"`
		DatasetDate string `json:"dataset_date,omitempty"`
	} `json:"meta"`
	Models []ArenaModelEntry `json:"models"`
}

// ArenaLeaderboardMap is category → leaderboard data.
type ArenaLeaderboardMap map[string]ArenaLeaderboardData

// SyncResult is the outcome of one sync pass.
type SyncResult struct {
	Success    bool   `json:"success"`
	ModelCount int    `json:"modelCount"`
	Source     string `json:"source"`
	Error      string `json:"error,omitempty"`
	Skipped    bool   `json:"skipped,omitempty"`
}

// vendorPrefixes are stripped from leaderboard model names before storing
// (OmniRoute VENDOR_PREFIXES): "anthropic/claude-opus-4-6" →
// "claude-opus-4-6".
var vendorPrefixes = []string{
	"anthropic/", "openai/", "google/", "meta/", "mistral/", "deepseek/",
	"xai/", "cohere/", "qwen/", "alibaba/", "nvidia/", "01-ai/", "zerox/",
	"together/", "fireworks/", "perplexity/", "ai21/",
}

// effortWords are the effort tokens a trailing parenthesised display-name
// suffix may fold into the id (OmniRoute EFFORT_WORDS): "Claude Opus 5.5
// (High)" → "claude-opus-5.5-high".
var effortWords = map[string]bool{
	"high": true, "low": true, "medium": true,
	"xhigh": true, "max": true, "thinking": true,
}

// normalizeModelName cleans a leaderboard model name: lowercase, drop the
// trailing harness annotation ("gpt-5.6-sol-xhigh (codex-harness)" — it
// describes the scaffold, not the model; OmniRoute HARNESS_ANNOTATION_RE),
// strip one known vendor prefix. HF display names are slugified (fold the
// effort word) before they reach this, so an effort suffix survives there.
func normalizeModelName(rawName string) string {
	name := strings.ToLower(strings.TrimSpace(rawName))
	if open := strings.LastIndex(name, "("); open >= 0 && strings.HasSuffix(name, ")") {
		name = strings.TrimSpace(name[:open])
	}
	for _, prefix := range vendorPrefixes {
		if rest, ok := strings.CutPrefix(name, prefix); ok {
			return rest
		}
	}
	return name
}

// stripVersionSuffix drops trailing dotted versions: "kimi-k2.6" →
// "kimi-k2", "qwen3.7.2" → "qwen3" (OmniRoute stripVersionSuffix, the
// bridging rule's second tier).
func stripVersionSuffix(id string) string {
	for {
		dot := strings.LastIndex(id, ".")
		if dot <= 0 || !isVersionTail(id[dot+1:]) {
			return id
		}
		id = id[:dot]
	}
}

// isVersionTail reports whether s is a dotted numeric run ("2", "6", "2.5").
func isVersionTail(s string) bool {
	if s == "" {
		return false
	}
	for _, part := range strings.Split(s, ".") {
		if part == "" {
			return false
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}

// MatchScore applies OmniRoute's findMatchingIntelligence bridge to one
// candidate model id, in order: exact, version-suffix-stripped, prefix
// (an intelligence name that starts the id at a "-" or "." boundary). The
// best score among prefix hits wins. Matching is model-keyed, never
// provider-keyed — a score never moves a request to another provider (§3),
// it only ranks the candidates the operator's routing already allows.
func MatchScore(index ScoreIndex, modelID string) (float64, bool) {
	if len(index) == 0 || modelID == "" {
		return 0, false
	}
	id := strings.ToLower(strings.TrimSpace(modelID))
	if score, ok := index[id]; ok {
		return score, true
	}
	if stripped := stripVersionSuffix(id); stripped != id {
		if score, ok := index[stripped]; ok {
			return score, true
		}
	}
	best, found := 0.0, false
	for name, score := range index {
		if strings.HasPrefix(id, name+"-") || strings.HasPrefix(id, name+".") {
			if !found || score > best {
				best, found = score, true
			}
		}
	}
	return best, found
}

// Transform normalizes leaderboard data into rows ready for
// ApplyIntelligenceRefresh. ELO scores fold into task-fit values in
// [0.4, 0.98] — never 0 or 1, leaving headroom for user overrides —
// computed per leaderboard (OmniRoute's formula):
//
//	taskFit = 0.4 + 0.58 * ((elo - minElo) / (maxElo - minElo || 1))
func Transform(boards ArenaLeaderboardMap, now time.Time) []db.IntelligenceRefresh {
	expiresAt := now.UTC().AddDate(0, 0, expiryDays).Format(time.RFC3339)
	var out []db.IntelligenceRefresh
	for category, board := range boards {
		tasks, ok := leaderboardCategoryTaskMap[category]
		if !ok || len(board.Models) == 0 {
			continue
		}
		minElo, maxElo := board.Models[0].Score, board.Models[0].Score
		for _, m := range board.Models {
			if m.Score < minElo {
				minElo = m.Score
			}
			if m.Score > maxElo {
				maxElo = m.Score
			}
		}
		rng := maxElo - minElo
		if rng == 0 {
			rng = 1
		}
		for _, m := range board.Models {
			model := normalizeModelName(m.Model)
			if model == "" {
				continue
			}
			fit := 0.4 + 0.58*((m.Score-minElo)/rng)
			fit = float64(int64(fit*10000+0.5)) / 10000
			rank := int64(m.Rank)
			ci := m.CI
			votes := int64(m.Votes)
			for _, task := range tasks {
				out = append(out, db.IntelligenceRefresh{
					Model:     model,
					Vendor:    strings.TrimSpace(m.Vendor),
					Category:  task,
					Rank:      &rank,
					Score:     fit,
					CI:        &ci,
					Votes:     &votes,
					License:   strings.TrimSpace(m.License),
					ExpiresAt: &expiresAt,
				})
			}
		}
	}
	return out
}

// LoadScores reads the resolved score index for a category from the repo.
// A failed or empty read returns a nil index: every candidate then ranks
// unscored and ordering degrades to the pre-existing behavior.
func LoadScores(ctx context.Context, repo *db.Repo, category string) ScoreIndex {
	if repo == nil {
		return nil
	}
	scores, err := repo.GetIntelligenceScores(ctx, category)
	if err != nil || len(scores) == 0 {
		return nil
	}
	return ScoreIndex(scores)
}
