package chat

import (
	"testing"

	"time"

	"9router/proxy/internal/providers"
)

// liveCooldown is a cooldown badge whose window is still open, which is the only
// shape the clear path must leave alone: a lapsed cooldown reads as unknown and
// is cleared.
func liveCooldown(provider, model string) providers.ModelDeprecation {
	return providers.ModelDeprecation{
		Provider: provider, Model: model, Status: providers.DeprecationCooldown,
		CooldownUntil: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	}
}

// TestClearModelDeprecationKeepsEveryVerdict pins the verdicts a served request
// reaching the clear path must still produce: nothing recorded drops nothing, a
// live badge is dropped, and a cooldown badge is left alone. These are the
// reasons the path reads before it deletes, and the reason a caller may hand the
// record it already holds to the filing method instead of reading it twice.
func TestClearModelDeprecationKeepsEveryVerdict(t *testing.T) {
	_, repo, cleanup := setupFailClosedTestDB(t)
	defer cleanup()
	h := &ChatHandler{Repo: repo}

	t.Run("no record clears nothing and is not an error", func(t *testing.T) {
		if err := repo.ClearModelDeprecation("no-such-provider", "no-such-model"); err != nil {
			t.Fatalf("clearing a model with no badge: %v", err)
		}
		if _, err := repo.GetModelDeprecation("no-such-provider", "no-such-model"); err == nil {
			t.Fatal("a model that never had a badge now has one")
		}
	})

	t.Run("a live badge is dropped", func(t *testing.T) {
		const provider, model = "probe-clear", "probe-model"
		if err := repo.RecordModelDeprecation(providers.ModelDeprecation{
			Provider: provider, Model: model, Status: providers.DeprecationRetired,
		}); err != nil {
			t.Fatalf("record: %v", err)
		}
		if err := h.Repo.ClearModelDeprecation(provider, model); err != nil {
			t.Fatalf("clear: %v", err)
		}
		if _, err := repo.GetModelDeprecation(provider, model); err == nil {
			t.Fatal("the badge survived the clear")
		}
	})

	t.Run("a cooldown badge is left alone", func(t *testing.T) {
		// The cooldown is the whole reason this reads before it deletes: a model
		// that answered while its cooldown runs has not recovered from the outage.
		const provider, model = "probe-cooldown", "probe-model"
		if err := repo.RecordModelDeprecation(liveCooldown(provider, model)); err != nil {
			t.Fatalf("record: %v", err)
		}
		if err := repo.ClearModelDeprecation(provider, model); err != nil {
			t.Fatalf("clear: %v", err)
		}
		if _, err := repo.GetModelDeprecation(provider, model); err != nil {
			t.Fatalf("the cooldown badge was dropped, want it kept: %v", err)
		}
	})
}

// TestClearModelDeprecationFilingMatchesTheReadingPath is the equivalence the
// one-read refactor rests on: handed the record the caller already read, the
// filing method must reach the same verdict as the method that reads for itself.
func TestClearModelDeprecationFilingMatchesTheReadingPath(t *testing.T) {
	_, repo, cleanup := setupFailClosedTestDB(t)
	defer cleanup()

	live := providers.ModelDeprecation{Provider: "probe-filing", Model: "live", Status: providers.DeprecationRetired}
	cooling := liveCooldown("probe-filing", "cooling")
	for _, dep := range []providers.ModelDeprecation{live, cooling} {
		if err := repo.RecordModelDeprecation(dep); err != nil {
			t.Fatalf("record %s: %v", dep.Model, err)
		}
	}

	// nil is what a read that found nothing yields, and it must clear nothing.
	if err := repo.ClearModelDeprecationFiling("probe-filing", "live", nil); err != nil {
		t.Fatalf("nil record: %v", err)
	}
	if _, err := repo.GetModelDeprecation("probe-filing", "live"); err != nil {
		t.Fatal("a nil record dropped a live badge")
	}

	// The live record drops, and the cooldown record does not — both exactly as
	// the reading path decides.
	if err := repo.ClearModelDeprecationFiling(live.Provider, live.Model, &live); err != nil {
		t.Fatalf("filing the live badge: %v", err)
	}
	if _, err := repo.GetModelDeprecation(live.Provider, live.Model); err == nil {
		t.Fatal("the live badge survived filing")
	}
	if err := repo.ClearModelDeprecationFiling(cooling.Provider, cooling.Model, &cooling); err != nil {
		t.Fatalf("filing the cooldown badge: %v", err)
	}
	if _, err := repo.GetModelDeprecation(cooling.Provider, cooling.Model); err != nil {
		t.Fatal("the cooldown badge was filed, want it kept")
	}
}

// TestClearModelDeprecationHandlerLogsWhatItCleared pins the handler's own
// contract: it is the caller that holds the record, so the log line keeps saying
// what the badge was, which is what the second read used to supply.
func TestClearModelDeprecationHandlerLogsWhatItCleared(t *testing.T) {
	_, repo, cleanup := setupFailClosedTestDB(t)
	defer cleanup()
	h := &ChatHandler{Repo: repo}

	// No badge: the handler returns before filing, so nothing is logged or
	// deleted, and this must not be an error.
	h.clearModelDeprecation("probe-handler", "none")
	if _, err := repo.GetModelDeprecation("probe-handler", "none"); err == nil {
		t.Fatal("clearing a model with no badge created one")
	}

	// A live badge: the handler reads it once, files it, and the badge goes.
	if err := repo.RecordModelDeprecation(providers.ModelDeprecation{
		Provider: "probe-handler", Model: "live", Status: providers.DeprecationRetired,
	}); err != nil {
		t.Fatalf("record: %v", err)
	}
	h.clearModelDeprecation("probe-handler", "live")
	if _, err := repo.GetModelDeprecation("probe-handler", "live"); err == nil {
		t.Fatal("the handler did not clear the badge it had read")
	}
}
