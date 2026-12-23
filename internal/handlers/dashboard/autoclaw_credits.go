package dashboard

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"9router/proxy/internal/handlerutil"
)

const autoClawCreditsEnvPath = "AUTOCLAW_SNAPSHOT"

// AutoClawLedgerEntry is one row of the app's own credit ledger: a model call
// that spent points, a claim, or a redeem.
type AutoClawLedgerEntry struct {
	Description string `json:"description"`
	Date        string `json:"date"`
	Amount      int    `json:"amount"`
}

// AutoClawCredits is the local snapshot of the AutoClaw desktop agent's
// account credits (Zai points).
type AutoClawCredits struct {
	Total        int                   `json:"total"`
	RewardPoints *int                  `json:"rewardPoints"`
	Ledger       []AutoClawLedgerEntry `json:"ledger"`
	CapturedAt   string                `json:"capturedAt"`
	Source       string                `json:"source"`
}

func autoClawCreditsPath() (string, error) {
	if override := os.Getenv(autoClawCreditsEnvPath); override != "" {
		return override, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".ciel", "state", "autoclaw-credits.json"), nil
}

// HandleGetAutoClawCredits handles GET /api/usage/autoclaw-credits.
//
// AutoClaw tracks its account credits (Zai points) inside its own desktop
// app: the balance crosses an IPC bridge to a private managed endpoint, so
// there is no upstream API for the gateway to call. A local collector
// (~/.ciel/bin/autoclaw-credits-snapshot.mjs, on a 5-minute systemd timer)
// reads the app's Credits panel over its CDP port and writes a snapshot
// here. This endpoint serves that file and answers 404 when it is absent —
// AutoClaw not installed, never run, or the collector not configured — which
// the dashboard renders as "no card" rather than a broken one.
func (h *DashboardHandler) HandleGetAutoClawCredits(w http.ResponseWriter, r *http.Request) {
	path, err := autoClawCreditsPath()
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "autoclaw credits snapshot unavailable")
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "autoclaw credits snapshot not found")
		return
	}
	var credits AutoClawCredits
	if err := json.Unmarshal(data, &credits); err != nil || credits.CapturedAt == "" {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "autoclaw credits snapshot unreadable")
		return
	}
	if _, err := time.Parse(time.RFC3339, credits.CapturedAt); err != nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "autoclaw credits snapshot unreadable")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	handlerutil.WriteJSON(w, http.StatusOK, credits)
}
