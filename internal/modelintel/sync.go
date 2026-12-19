package modelintel

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/log"
)

// Fetch seam: the leaderboard HTTP reads behind one function variable so
// tests inject fixtures and never dial the network (api.wulong.dev and the
// Hugging Face datasets-server are untestable in unit tests).

// FetchLeaderboards resolves both configured leaderboards. The live
// implementation reads the primary scraper API first and, only when it
// yields no usable board, the official Hugging Face dataset — sources are
// never blended in one refresh (OmniRoute fetchArenaLeaderboards).
var FetchLeaderboards = func(ctx context.Context) (ArenaLeaderboardMap, error) {
	boards, primaryErr := fetchWulong(ctx)
	if primaryErr == nil && usableBoards(boards) {
		return boards, nil
	}
	hfBoards, hfErr := fetchHuggingFace(ctx)
	if hfErr == nil && usableBoards(hfBoards) {
		if primaryErr != nil {
			log.Warn("modelintel", "primary leaderboard source unusable, served from the Hugging Face fallback", "error", primaryErr.Error())
		} else {
			log.Warn("modelintel", "primary leaderboard source returned no models, served from the Hugging Face fallback")
		}
		return hfBoards, nil
	}
	// Primary answered with empty boards: keep the empty contract instead of
	// failing the sync (a refresh resolves to zero rows and stores nothing).
	if primaryErr == nil {
		return boards, nil
	}
	return nil, fmt.Errorf("arena leaderboards: primary: %w; huggingface: %w", primaryErr, hfErr)
}

func usableBoards(boards ArenaLeaderboardMap) bool {
	for _, b := range boards {
		if len(b.Models) > 0 {
			return true
		}
	}
	return false
}

// leaderboardHTTPClient is the pooled client both sources share; nothing in
// a sync is latency-sensitive enough to justify per-request clients.
var leaderboardHTTPClient = &http.Client{
	Timeout: 30 * time.Second,
}

// wulongURL is the primary Arena leaderboard API (OmniRoute ARENA_ELO_API_BASE).
const wulongURL = "https://api.wulong.dev/arena-ai-leaderboards/v1/leaderboard"

// fetchCategories are the leaderboards the sync reads (FETCH_CATEGORIES).
var fetchCategories = []string{"text", "code"}

func fetchWulong(ctx context.Context) (ArenaLeaderboardMap, error) {
	boards := ArenaLeaderboardMap{}
	var failures []string
	for _, category := range fetchCategories {
		board, err := fetchWulongCategory(ctx, category)
		if err != nil {
			failures = append(failures, err.Error())
			continue
		}
		boards[category] = board
	}
	if len(boards) == 0 {
		return nil, fmt.Errorf("wulong: all fetches failed: %s", strings.Join(failures, "; "))
	}
	return boards, nil
}

func fetchWulongCategory(ctx context.Context, category string) (ArenaLeaderboardData, error) {
	var board ArenaLeaderboardData
	url := wulongURL + "?name=" + category
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return board, fmt.Errorf("wulong %s: %w", category, err)
	}
	resp, err := leaderboardHTTPClient.Do(req)
	if err != nil {
		return board, fmt.Errorf("wulong %s: %w", category, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return board, fmt.Errorf("wulong %s: read: %w", category, err)
	}
	if resp.StatusCode != http.StatusOK {
		return board, fmt.Errorf("wulong %s: status %d: %.100s", category, resp.StatusCode, string(body))
	}
	if err := json.Unmarshal(body, &board); err != nil {
		return board, fmt.Errorf("wulong %s: invalid JSON: %w", category, err)
	}
	return board, nil
}

// HF dataset fallback (OmniRoute arenaEloHfSource.ts): the official
// lmarena-ai/leaderboard-dataset through the datasets-server, mapped onto the
// same shape the transform consumes ("overall" → text, "coding" → code).
const (
	hfFilterURL  = "https://datasets-server.huggingface.co/filter"
	hfDataset    = "lmarena-ai/leaderboard-dataset"
	hfPageLength = 100
	hfMaxPages   = 10
)

// hfCategoryMap: HF dataset category → leaderboard name.
var hfCategoryMap = map[string]string{"overall": "text", "coding": "code"}

type hfRow struct {
	Row struct {
		ModelName     string   `json:"model_name"`
		Organization  *string  `json:"organization"`
		License       *string  `json:"license"`
		Rating        float64  `json:"rating"`
		RatingLower   *float64 `json:"rating_lower"`
		RatingUpper   *float64 `json:"rating_upper"`
		VoteCount     *int     `json:"vote_count"`
		Rank          *int     `json:"rank"`
		PublishedDate *string  `json:"leaderboard_publish_date"`
	} `json:"row"`
}

func fetchHuggingFace(ctx context.Context) (ArenaLeaderboardMap, error) {
	boards := ArenaLeaderboardMap{}
	var failures []string
	for hfCategory, leaderboard := range hfCategoryMap {
		board, err := fetchHFCategory(ctx, hfCategory, leaderboard)
		if err != nil {
			failures = append(failures, err.Error())
			continue
		}
		if len(board.Models) == 0 {
			failures = append(failures, fmt.Sprintf("hf %s: no rows", hfCategory))
			continue
		}
		boards[leaderboard] = board
	}
	if len(boards) == 0 {
		return nil, fmt.Errorf("huggingface fallback failed: %s", strings.Join(failures, "; "))
	}
	return boards, nil
}

func fetchHFCategory(ctx context.Context, hfCategory, leaderboard string) (ArenaLeaderboardData, error) {
	var board ArenaLeaderboardData
	board.Meta.Leaderboard = leaderboard
	where := fmt.Sprintf(`"category"='%s'`, hfCategory)
	for page := 0; page < hfMaxPages; page++ {
		url := fmt.Sprintf("%s?dataset=%s&config=text&split=latest&where=%s&offset=%d&length=%d",
			hfFilterURL, hfDataset, where, page*hfPageLength, hfPageLength)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return board, fmt.Errorf("hf %s: %w", hfCategory, err)
		}
		resp, err := leaderboardHTTPClient.Do(req)
		if err != nil {
			return board, fmt.Errorf("hf %s: %w", hfCategory, err)
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		_ = resp.Body.Close()
		if readErr != nil {
			return board, fmt.Errorf("hf %s: read: %w", hfCategory, readErr)
		}
		if resp.StatusCode != http.StatusOK {
			return board, fmt.Errorf("hf %s: status %d: %.100s", hfCategory, resp.StatusCode, string(body))
		}
		var pageData struct {
			Rows         []hfRow `json:"rows"`
			NumRowsTotal int     `json:"num_rows_total"`
		}
		if err := json.Unmarshal(body, &pageData); err != nil {
			return board, fmt.Errorf("hf %s: invalid JSON: %w", hfCategory, err)
		}
		if len(pageData.Rows) == 0 {
			break
		}
		for i, hf := range pageData.Rows {
			row := hf.Row
			if board.Meta.DatasetDate == "" && row.PublishedDate != nil {
				board.Meta.DatasetDate = *row.PublishedDate
			}
			lower, upper := row.Rating, row.Rating
			if row.RatingLower != nil {
				lower = *row.RatingLower
			}
			if row.RatingUpper != nil {
				upper = *row.RatingUpper
			}
			votes := 0
			if row.VoteCount != nil {
				votes = *row.VoteCount
			}
			rank := len(board.Models) + i + 1
			if row.Rank != nil {
				rank = *row.Rank
			}
			board.Models = append(board.Models, ArenaModelEntry{
				Rank:    rank,
				Model:   slugifyArenaDisplayName(row.ModelName),
				Vendor:  lo0(row.Organization),
				Score:   row.Rating,
				CI:      (upper - lower) / 2,
				Votes:   votes,
				License: lo0(row.License),
			})
		}
		if len(board.Models) >= pageData.NumRowsTotal {
			break
		}
	}
	return board, nil
}

func lo0(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// slugifyArenaDisplayName turns an Arena display name into a model id
// (OmniRoute slugifyArenaDisplayName): "Claude Opus 5.5 (High)" →
// "claude-opus-5.5-high". A recognised effort word in the trailing
// parentheses folds into the id; any other parenthetical (a harness
// annotation) is dropped.
func slugifyArenaDisplayName(displayName string) string {
	name := strings.TrimSpace(displayName)
	effort := ""
	if open := strings.LastIndex(name, "("); open >= 0 && strings.HasSuffix(name, ")") {
		inner := strings.ToLower(strings.TrimSpace(name[open+1 : len(name)-1]))
		if effortWords[inner] {
			effort = inner
		}
		name = strings.TrimSpace(name[:open])
	}
	base := strings.ToLower(strings.Join(strings.Fields(name), "-"))
	if effort != "" {
		return base + "-" + effort
	}
	return base
}

// envInt reads an integer env var, falling back to def when unset or malformed.
func envInt(name string, def int) int {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

// kvScope is the namespace the sync's own bookkeeping lives in: the failure
// backoff stamp and the last error (OmniRoute's key_value["arena_elo"] rows).
const kvScope = "model_intelligence"

// backoffWindow is how long a failed sync suppresses retries: a quarter of
// the interval (6 h at the daily default), so a rate-limited upstream is not
// hammered by the periodic tick (OmniRoute BACKOFF_MS).
func backoffWindow() time.Duration {
	return time.Duration(SyncIntervalMs()) * time.Millisecond / 4
}

// syncMu serialises sync passes: the periodic job and a manual POST can
// never interleave (OmniRoute syncInProgress).
var syncMu sync.Mutex

// Sync runs one fetch → transform → refresh pass. All failures are
// returned, never panicked or fatal — a dead leaderboard must not take the
// gateway with it, and the stored dataset is only replaced on a successful
// fetch. dryRun fetches and transforms but writes nothing.
func Sync(ctx context.Context, repo *db.Repo, dryRun bool) SyncResult {
	if repo == nil {
		return SyncResult{Source: Source, Error: "no repository"}
	}
	syncMu.Lock()
	defer syncMu.Unlock()

	intervalMs := SyncIntervalMs()
	if !dryRun {
		// Freshness guard: a dataset synced within the interval is still
		// good — skip the fetch entirely (the boot fast path).
		if latest, err := repo.GetLatestIntelligenceSync(ctx, Source); err == nil && latest != "" {
			if at, err := time.Parse(time.RFC3339Nano, latest); err == nil {
				if age := time.Since(at); age >= 0 && age < time.Duration(intervalMs)*time.Millisecond {
					count := sourceRowCount(ctx, repo)
					return SyncResult{Success: true, ModelCount: count, Source: Source, Skipped: true}
				}
			}
		}
		// Failure backoff: a recent failed sync means the upstream is
		// probably still down — skip instead of hammering it.
		if failedAt, err := repo.GetKV(kvScope, "lastFailedAt"); err == nil && failedAt != "" {
			if at, err := time.Parse(time.RFC3339Nano, failedAt); err == nil {
				if time.Since(at) < backoffWindow() {
					return SyncResult{Source: Source, Error: "skipping sync: recent failure within backoff window", Skipped: true}
				}
			}
		}
	}

	boards, err := FetchLeaderboards(ctx)
	if err != nil {
		return recordFailure(ctx, repo, err.Error(), dryRun)
	}
	entries := Transform(boards, time.Now())
	if dryRun {
		return SyncResult{Success: true, ModelCount: len(entries), Source: Source}
	}
	if len(entries) == 0 {
		// An empty fetch must not drain the stored dataset (same rule as the
		// failed-fetch one): report success with nothing written.
		return SyncResult{Success: true, ModelCount: 0, Source: Source}
	}
	if _, _, err := repo.ApplyIntelligenceRefresh(ctx, Source, entries); err != nil {
		return recordFailure(ctx, repo, err.Error(), dryRun)
	}
	_ = repo.SetKV(kvScope, "lastError", "")
	_ = repo.DeleteKV(kvScope, "lastFailedAt")
	return SyncResult{Success: true, ModelCount: len(entries), Source: Source}
}

func recordFailure(ctx context.Context, repo *db.Repo, message string, dryRun bool) SyncResult {
	if !dryRun {
		// Persist the failure so restarts and periodic ticks back off
		// instead of retrying a dead upstream in a loop.
		_ = repo.SetKV(kvScope, "lastFailedAt", time.Now().UTC().Format(time.RFC3339Nano))
		_ = repo.SetKV(kvScope, "lastError", message)
	}
	return SyncResult{Success: false, Source: Source, Error: message}
}

func sourceRowCount(ctx context.Context, repo *db.Repo) int {
	entries, err := repo.ListIntelligence(ctx, Source, "")
	if err != nil {
		return 0
	}
	return len(entries)
}

// Enabled reports the effective feature flag: default on, ARENA_ELO_SYNC_ENABLED
// set false to opt out (the same env the job registry gate reads).
func Enabled() bool {
	return envFlagEnabled("ARENA_ELO_SYNC_ENABLED", true)
}

func envFlagEnabled(name string, def bool) bool {
	v, ok := os.LookupEnv(name)
	if !ok {
		return def
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	return def
}

// ClearSynced removes every synced row (the DELETE /api/intelligence/sync
// contract: deletable per source). Overrides are never touched.
func ClearSynced(ctx context.Context, repo *db.Repo) (int64, error) {
	return repo.DeleteIntelligenceBySource(ctx, Source)
}
