package dashboard

import (
	"9router/proxy/internal/db"
	"9router/proxy/internal/log"
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"sync"
	"time"
)

// Auto-sync for the jailbreak preset library.
//
// The GitHub path in jailbreak_import.go answers "give me these prompts now":
// the operator names a repository, the importer writes one preset per file, and
// the story ends there. That is right for a one-shot fill and wrong for a
// collection whose prompts change — a new model file appears, a prompt is
// rewritten, and the operator's library has no way to hear about it. This file
// turns the same fetch into a standing subscription: a source is a repository
// the operator follows, and a pass re-reads every file it lists.
//
// Three rules keep it safe to run unattended:
//
//   - Only presets this worker wrote are rewritten. A preset carries its origin
//     (JailbreakDoc.SyncOrigin), and a pass touches a preset only when that
//     origin names the source it came from. A preset typed, uploaded or
//     imported by hand has no origin, so every pass is invisible to it — which
//     is what stops a background write from reverting an operator's edit.
//   - Nothing upstream is ever deleted. A file that disappears from the
//     repository leaves its preset in place and is reported as orphaned; the
//     operator removes it by hand. A subscription that silently deleted rows
//     could not be undone by reading a log.
//   - Every source is opt-in and removable. The seeded default follows
//     togg53192-cmd/jailbreaks so a fresh install has a library worth looking
//     at, and an operator who wants none of it deletes the source and the
//     presets stay — sync only ever adds and rewrites, it never clears.
//
// Naming: a preset id is derived from the repository and file, in the
// owner_repo-model form the operator asked for, so "togg53192-cmd/jailbreaks
// → DeepSeek/deepseek v4.md" becomes the preset
// "togg53192-cmd_jailbreaks-deepseek-v4" and two collections that both carry a
// deepseek file do not collide. A file already following the convention keeps
// its own name.

// jailbreakSyncScope is the kv scope holding the operator's sync sources.
const jailbreakSyncScope = "jailbreak_sync"

// jailbreakSyncSourceKey is the kv key of the source list. The whole list is
// one JSON document rather than one row per source: it is read and written as a
// unit by the worker, and a list the operator can reorder is one value.
const jailbreakSyncSourceKey = "sources"

// Seeded on first read so a fresh install has a library worth looking at. The
// operator can delete it, and deleting it changes nothing about the presets it
// already wrote.
func defaultJailbreakSyncSources() []JailbreakSyncSource {
	return []JailbreakSyncSource{{
		ID:      "jailbreaks-default",
		Target:  "togg53192-cmd/jailbreaks",
		Enabled: true,
	}}
}

// JailbreakSyncSource is one repository the preset library follows.
type JailbreakSyncSource struct {
	ID string `json:"id"`
	// Target is anything parseJailbreakImportTarget accepts: an
	// "owner/repo" shorthand, a GitHub URL, or a raw file URL.
	Target string `json:"target"`
	// Ref pins a branch, tag or sha. Empty follows the repository default,
	// which is what an operator who does not care about versions wants.
	Ref string `json:"ref,omitempty"`
	// Enabled is the operator's switch. A disabled source is kept and never
	// fetched, so pausing a collection is not the same as forgetting it.
	Enabled bool `json:"enabled"`
	// Name is the label the dashboard shows. Derived from the target when the
	// operator does not give one, so a source added by hand still reads well in
	// a list.
	Name string `json:"name,omitempty"`
	// LastSyncAt / LastError report the previous pass, so the panel can show
	// "synced 4 minutes ago" or the reason a fetch keeps failing without the
	// operator opening a log.
	LastSyncAt string `json:"lastSyncAt,omitempty"`
	LastError  string `json:"lastError,omitempty"`
	// LastResult is the summary of the most recent pass: what it wrote, what it
	// rewrote, and what upstream no longer lists.
	LastResult *JailbreakSyncResult `json:"lastResult,omitempty"`
}

// JailbreakSyncResult is what one pass did, per source.
type JailbreakSyncResult struct {
	Written  int `json:"written"`
	Updated  int `json:"updated"`
	Orphaned int `json:"orphaned"`
	Failed   int `json:"failed"`
	// Files is the per-file detail: each entry names the file, the preset it
	// resolved to, and what the pass did with it.
	Files []JailbreakSyncFile `json:"files,omitempty"`
}

// JailbreakSyncFile is one file of one pass.
type JailbreakSyncFile struct {
	Path   string `json:"path"`
	Preset string `json:"preset,omitempty"`
	Action string `json:"action"` // "written", "updated", "unchanged", "orphaned", "failed"
	Reason string `json:"reason,omitempty"`
}

// jailbreakSyncStore is the persistence seam. Everything the worker needs from
// the database is behind it, so a test drives the same code path with an
// in-memory store and never opens SQLite.
type jailbreakSyncStore interface {
	// ListSources / SaveSources read and write the operator's subscriptions.
	ListSources(ctx context.Context) ([]JailbreakSyncSource, error)
	SaveSources(ctx context.Context, sources []JailbreakSyncSource) error
	// Presets lists the whole library, so a pass can tell which presets it owns
	// and which files upstream no longer lists.
	Presets(ctx context.Context) ([]*db.JailbreakDoc, error)
	// SavePreset writes one preset, owned by the source named in origin.
	SavePreset(ctx context.Context, preset *db.JailbreakDoc) error
	// FetchFiles lists the files of one source, in repository order, and reports
	// the ones the caps dropped. The skip list is part of the contract, not a
	// side channel: a 337-file collection contributes 195, and a pass that
	// discarded the other 142 silently would leave the operator believing the
	// collection is fully synced when two thirds of it was capped.
	FetchFiles(ctx context.Context, src JailbreakSyncSource) ([]githubFile, []jailbreakImportRefusal, string, error)
	// FetchText reads one file's body at the ref the pass resolved.
	FetchText(ctx context.Context, src JailbreakSyncSource, ref, path string) (string, error)
}

// jailbreakSync is the worker: one pass over every enabled source, guarded so
// two passes never overlap.
type jailbreakSync struct {
	store  jailbreakSyncStore
	client *http.Client

	mu      sync.Mutex
	running bool
	// lastPassAt gates the periodic loop, which is time-based rather than
	// ticker-based: a pass that takes a long time must not queue another.
	lastPassAt time.Time
}

// JailbreakSyncInterval is how often the periodic loop runs. A prompt
// collection changes on the order of days; every hour is frequent enough to
// feel live and cheap enough to ignore on a one-vCPU box.
const JailbreakSyncInterval = time.Hour

// NewJailbreakSync builds the production worker over the real repository.
func NewJailbreakSync(repo *db.Repo) *jailbreakSync {
	return &jailbreakSync{
		store:  &jailbreakSyncRepoStore{repo: repo},
		client: &http.Client{Timeout: jailbreakImportTimeout},
	}
}

// Run executes one pass over every enabled source and returns what it did.
// It is safe to call concurrently: a second caller while a pass runs gets
// ErrJailbreakSyncBusy rather than two passes racing.
var ErrJailbreakSyncBusy = fmt.Errorf("a preset sync is already running")

func (s *jailbreakSync) Run(ctx context.Context) ([]JailbreakSyncOutcome, error) {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return nil, ErrJailbreakSyncBusy
	}
	s.running = true
	s.lastPassAt = time.Now()
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
	}()

	sources, err := s.store.ListSources(ctx)
	if err != nil {
		return nil, fmt.Errorf("list sync sources: %w", err)
	}
	outcomes := make([]JailbreakSyncOutcome, 0, len(sources))
	// The per-source status is folded back into the list that is written, so
	// the next read of the sources — the panel, or the next pass — sees the
	// timestamp and the error the operator needs. runOne takes its source by
	// value (it is a snapshot, mutated only inside the pass), so the outcome is
	// the only place the result lands.
	updated := make(map[string]JailbreakSyncSource, len(sources))
	for _, src := range sources {
		if !src.Enabled {
			continue
		}
		outcome := s.runOne(ctx, src)
		outcomes = append(outcomes, outcome)
		updated[outcome.Source.ID] = outcome.Source
	}
	for i := range sources {
		if folded, ok := updated[sources[i].ID]; ok {
			sources[i] = folded
		}
	}
	// The write-back happens even when a pass failed partway: a source that
	// looks like it never ran is the one failure the operator cannot diagnose
	// from the panel.
	if err := s.store.SaveSources(ctx, sources); err != nil {
		return outcomes, fmt.Errorf("save sync sources: %w", err)
	}
	return outcomes, nil
}

// JailbreakSyncOutcome is one source's pass, as the worker reports it.
type JailbreakSyncOutcome struct {
	Source JailbreakSyncSource `json:"source"`
	Result JailbreakSyncResult `json:"result"`
}

// runOne syncs one source and folds the result back into the source record.
func (s *jailbreakSync) runOne(ctx context.Context, src JailbreakSyncSource) JailbreakSyncOutcome {
	result := JailbreakSyncResult{Files: make([]JailbreakSyncFile, 0)}
	fail := func(err error) JailbreakSyncOutcome {
		result.Failed++
		result.Files = append(result.Files, JailbreakSyncFile{Action: "failed", Reason: err.Error()})
		src.LastError = err.Error()
		src.LastSyncAt = time.Now().UTC().Format(time.RFC3339)
		return JailbreakSyncOutcome{Source: src, Result: result}
	}

	files, skipped, ref, err := s.store.FetchFiles(ctx, src)
	if err != nil {
		return fail(err)
	}
	// A collection larger than the caps contributes only what fits, and the rest
	// is reported as failed with the reason: 195 of 337 written and no mention of
	// the other 142 is a library that silently stops at two thirds.
	for _, drop := range skipped {
		result.Failed++
		result.Files = append(result.Files, JailbreakSyncFile{
			Path: drop.Path, Action: "failed", Reason: drop.Reason,
		})
	}
	presets, err := s.store.Presets(ctx)
	if err != nil {
		return fail(err)
	}

	origin := jailbreakSyncOrigin(src, ref)
	// The presets this source owns, keyed by the path it wrote them from. The
	// set of paths upstream lists minus this set is what went missing.
	mine := make(map[string]*db.JailbreakDoc, len(files))
	for _, p := range presets {
		if p.SyncOrigin == origin && p.SyncPath != "" {
			mine[p.SyncPath] = p
		}
	}

	// The claimed-stem set stops a short file name from stealing a sibling's
	// model: "deepseek" must not claim the id "deepseek-v4" already holds.
	claimed := jailbreakClaimedStems(files)
	listed := make(map[string]bool, len(files))
	for _, f := range files {
		listed[f.Path] = true
		text, err := s.store.FetchText(ctx, src, ref, f.Path)
		if err != nil {
			result.Failed++
			result.Files = append(result.Files, JailbreakSyncFile{Path: f.Path, Action: "failed", Reason: err.Error()})
			continue
		}
		id := jailbreakSyncPresetID(src, f.Path)
		existing := mine[f.Path]
		action := "written"
		if existing != nil {
			action = "updated"
			// An unchanged body is not rewritten: an operator may have retitled
			// or rearranged the preset, and rewriting an identical prompt only
			// to bump UpdatedAt would mark their edit as "no change" and hide
			// when the prompt last actually moved.
			if existing.Prompt == text {
				action = "unchanged"
			}
		}
		if action == "unchanged" {
			result.Files = append(result.Files, JailbreakSyncFile{Path: f.Path, Preset: id, Action: action})
			continue
		}
		doc := &db.JailbreakDoc{
			ID:         id,
			Name:       jailbreakSyncPresetName(src, f.Path),
			Prompt:     text,
			Source:     fmt.Sprintf("%s@%s/%s", src.Target, ref, f.Path),
			Kind:       jailbreakImportKind(jailbreakFileStem(f.Path)),
			Keywords:   jailbreakImportKeywords(jailbreakFileStem(f.Path), claimed),
			SyncOrigin: origin,
			SyncPath:   f.Path,
			// A synced preset's arrangement place is the operator's to move, so
			// an update never writes Order: a preset the operator dragged to the
			// top of a long library must stay there.
		}
		if existing != nil {
			// Everything the operator owns is carried across: an update
			// rewrites the prompt, not the preset's title, its place in the
			// library, its creation date, or the display fields they edited.
			// The prompt, keywords and source are the only things upstream
			// owns.
			doc.Name = existing.Name
			doc.Order = existing.Order
			doc.CreatedAt = existing.CreatedAt
			doc.Keywords = mergeSyncKeywords(existing.Keywords, doc.Keywords)
			doc.Excludes = existing.Excludes
			doc.Position = existing.Position
			doc.Mode = existing.Mode
			doc.Enabled = existing.Enabled
		}
		if err := s.store.SavePreset(ctx, doc); err != nil {
			result.Failed++
			result.Files = append(result.Files, JailbreakSyncFile{Path: f.Path, Action: "failed", Reason: err.Error()})
			continue
		}
		if action == "written" {
			result.Written++
		} else {
			result.Updated++
		}
		result.Files = append(result.Files, JailbreakSyncFile{Path: f.Path, Preset: id, Action: action})
	}

	// Anything this source owned that upstream no longer lists is orphaned, not
	// deleted: the operator decides.
	for p := range mine {
		if !listed[p] {
			result.Orphaned++
			result.Files = append(result.Files, JailbreakSyncFile{Path: p, Preset: mine[p].ID, Action: "orphaned"})
		}
	}

	sort.SliceStable(result.Files, func(i, j int) bool { return result.Files[i].Path < result.Files[j].Path })
	src.LastError = ""
	src.LastSyncAt = time.Now().UTC().Format(time.RFC3339)
	last := result
	src.LastResult = &last
	return JailbreakSyncOutcome{Source: src, Result: result}
}

// Start makes the worker periodic: a first pass shortly after boot, then one
// every JailbreakSyncInterval. A failing pass is logged and retried on the next
// tick, which is the same shape StartBackgroundCatalogSync uses for the model
// catalog: a pass that fails tells the operator why on the next attempt rather
// than silently stopping.
func (s *jailbreakSync) Start(ctx context.Context) {
	go func() {
		// Wait for the gateway to finish booting before hitting GitHub: a pass
		// that runs while the schema is still being applied fails for a reason
		// that has nothing to do with the repository.
		select {
		case <-ctx.Done():
			return
		case <-time.After(45 * time.Second):
		}

		if _, err := s.Run(ctx); err != nil && !errors.Is(err, ErrJailbreakSyncBusy) {
			log.Warn("jailbreak_sync", "initial preset sync failed", "error", err)
		}

		ticker := time.NewTicker(JailbreakSyncInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.mu.Lock()
				idle := time.Since(s.lastPassAt) < JailbreakSyncInterval
				s.mu.Unlock()
				if idle {
					// A manual pass ran recently; the periodic one would only
					// re-read the same bytes.
					continue
				}
				if _, err := s.Run(ctx); err != nil && !errors.Is(err, ErrJailbreakSyncBusy) {
					log.Warn("jailbreak_sync", "periodic preset sync failed", "error", err)
				}
			}
		}
	}()
}

var (
	presetSyncOnce   sync.Once
	presetSyncWorker *jailbreakSync
)

func (h *DashboardHandler) syncWorker() *jailbreakSync {
	if h.jailbreakSync != nil {
		return h.jailbreakSync
	}
	return presetSyncWorker
}
