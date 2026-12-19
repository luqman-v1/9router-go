package dashboard

import (
	json "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/keikey"
	"9router/proxy/internal/log"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/models"
)

// HandleGetApiKeys handles GET /api/keys.
//
// Issue #199 makes the secret readable again so the dashboard can reveal and
// copy it, which reverses the F-6 contract. That reversal is scoped to
// dashboard credentials: a caller holding only an engine client key — the
// credential handed to Cursor or Claude Code — still gets the masked value, so
// one leaked key cannot dump the whole key set.
func (h *DashboardHandler) HandleGetApiKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := h.Repo.GetApiKeys()
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	privileged := middleware.CallerIsDashboardPrivileged(h.Repo, r)
	// Access is a second table, so it is read in one query for the whole list
	// rather than once per key. A read failure must NOT read as "no
	// restriction": the gate fails closed on exactly that error (see
	// internal/handlers/chat/access.go), so reporting the keys as unrestricted
	// here would have the dashboard advertise an open key the request path is
	// in fact denying. Every key is reported restricted-with-nothing-allowed
	// instead, which is the safe direction and matches what the gate will do.
	allowlists, err := h.Repo.GetAllowedModelsForKeys(apiKeyIDs(keys))
	accessReadFailed := err != nil
	if accessReadFailed {
		log.Error("apikeys", "read model allowlists for the key list failed; reporting every key as restricted", "error", err)
		allowlists = map[string][]string{}
	}
	// The effective policy is the key's own rows unioned with its plan's, which
	// is what the gate enforces. The plan half is one joined query for the whole
	// page for the same reason the allowlist is.
	plans, planErr := h.Repo.GetPlansForKeys(apiKeyIDs(keys))
	if planErr != nil && !errors.Is(planErr, db.ErrNoPlansTable) {
		// The plan half of the union is unknown for every key on this page, so
		// the union is unknown — the same fail-closed answer as above rather
		// than reporting the own rows as if they were the whole policy.
		log.Error("apikeys", "read plans for the key list failed; reporting every key as restricted", "error", planErr)
		accessReadFailed = true
	}

	// The spend a tokenQuota is measured against is one statement for the
	// whole page: the ledger scan the sum runs over is the listing's heaviest
	// read, and paying it once per row was the N+1 that dominated the request
	// on a ledger past a hundred thousand rows.
	usage, usageErr := h.Repo.GetApiKeyTokenUsageForKeys(r.Context(), keys)
	if usageErr != nil {
		// A read failure reports 0 rather than failing the listing, because
		// the progress bar is informational; the limiter enforces the same
		// quota from the same repository read on the request path.
		log.Warn("apikeys", "usage read for the key list failed; reporting zero spend", "error", usageErr)
		usage = map[string]int{}
	}

	sanitized := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		if k == nil {
			continue
		}
		var access keyAccess
		if accessReadFailed {
			access = keyAccess{Restricted: true, Allow: []string{}}
		} else {
			// The key's rows alone understate the policy whenever a plan is
			// attached, and the direction is always widening (see
			// withPlanPatterns), so the union is what "what may this key call"
			// has to answer.
			access = accessFromPatterns(unionModelPatterns(allowlists[k.ID], plans[k.ID].AllowedModels))
		}
		sanitized = append(sanitized, map[string]any{
			// The Node dashboard reads access{restricted,allow}; Go's own
			// clients read the columns above. `access` is the EFFECTIVE policy
			// — the key's rows unioned with its plan's — because that is what
			// the gate enforces and what an operator reading the list means by
			// "what may this key call".
			"access": access,
			"id":     k.ID, "key": apiKeySecretFor(k, privileged), "keyDisplay": apiKeyDisplay(k), "name": k.Name,
			"machineId": k.MachineID, "isActive": k.IsActive, "createdAt": k.CreatedAt,
			// The governance columns belong in the list, not only behind a
			// per-key fetch: the dashboard has to tell a constrained key from
			// an unconstrained one at a glance, and omitting them here made
			// every row read as "unrestricted" no matter what was set.
			"rateLimitRpm":         intOrZero(k.RateLimitRPM),
			"rateLimitTpm":         intOrZero(k.RateLimitTPM),
			"rateLimitConcurrency": intOrZero(k.RateLimitConcurrency),
			"rateLimitRph":         intOrZero(k.RateLimitRPH),
			"rateLimitRpd":         intOrZero(k.RateLimitRPD),
			"tokenQuota":           intOrZero(k.TokenQuota),
			"queueTimeoutMs":       intOrZero(k.QueueTimeoutMs),
			// F-2 per-period budget. They travel with the row for the same
			// reason the rate limits do: a key with a ceiling configured has to
			// be distinguishable from one without at a glance, and omitting
			// them made every row read as unbudgeted.
			"limitMicros":  k.LimitMicros,
			"limitTokens":  k.LimitTokens,
			"budgetPeriod": k.BudgetPeriod,
			"alertPct":     k.AlertPct,
			"hardCutoff":   k.HardCutoff,
			// F-3 plan assignment. It travels with the row because a plan can
			// arm the budget while every column on the key reads zero: the
			// policy modal uses it to decide the spend read is worth paying,
			// and the read endpoint then reports the plan-resolved ceiling.
			"planId": stringOrEmpty(k.PlanID),
			// The per-session caps (#2721) travel with the row for the same
			// reason the period budget does: a capped session has to be
			// distinguishable from an uncapped one at a glance.
			"maxBudgetPerSession": k.MaxBudgetPerSession,
			"maxIterations":       k.MaxIterations,
			"requireSessionID":    k.RequireSessionID,
			// The temporary top-up (#2723) travels with the row so the operator
			// can see the raise in force and when it expires, and clear it.
			"tempBudgetIncreaseMicros": k.TempBudgetIncreaseMicros,
			"tempBudgetExpiry":         k.TempBudgetExpiry,
			// The context ceiling of one request. 0 means the model's own
			// window applies.
			"contextLimit": intOrZero(k.ContextLimit),
			"expiresAt":    stringOrEmpty(k.ExpiresAt),
			"lastUsedAt":   stringOrEmpty(k.LastUsedAt),
			"usedCount":    intOrZero(k.UsedCount),
			"metadata":     stringOrEmpty(k.Metadata),
			// The operator-facing note (issue #2318) travels with the row so
			// the endpoint table can show it without a second fetch.
			"note": stringOrEmpty(k.Note),
			// #365 The spend a tokenQuota is measured against. The dashboard
			// renders it against the quota as a progress bar and offers a
			// reset, so it has to travel with the row: without it every
			// exhausted key looked untouched and every untouched one looked
			// exhausted.
			"usedTokens": usage[k.ID],
		})
	}
	handlerutil.WriteJSON(w, http.StatusOK, sanitized)
}

// apiKeySecretFor returns the stored secret to a dashboard credential and the
// masked value to everyone else. Rows written before issue #199 hold only an
// argon2id verifier, so their plaintext is unrecoverable and the caller gets an
// empty string; the row falls back to its masked display in the UI.
func apiKeySecretFor(k *models.APIKey, privileged bool) string {
	if !privileged || db.IsHashedKeyRow(k) {
		return ""
	}
	return k.Key
}

// apiKeyDisplay returns the masked value for a key, falling back to masking
// the plaintext on the fly for a row that never recorded one.
func apiKeyDisplay(k *models.APIKey) string {
	if k.KeyDisplay != nil && *k.KeyDisplay != "" {
		return *k.KeyDisplay
	}
	return maskClientKey(k.Key)
}

// maskClientKey shows the first/last few chars of a client key (dashboard
// display only).
//
// The mask keeps the key's exact length. Collapsing the middle to a single
// ellipsis told the reader two things it had no business knowing: that the key
// was longer than twelve characters, and roughly how much longer. A mask whose
// length tracks the thing it hides is not a mask — it is a length oracle.
//
// Keeping the count also means a revealed key and its mask occupy the same
// width, so the row does not reflow when the operator presses reveal and the
// buttons beside the value stay where they were.
func maskClientKey(key string) string {
	n := handlerutil.RuneCount(key)
	if n <= 12 {
		return "***"
	}
	const prefix = 6
	const suffix = 4
	return handlerutil.RunePrefix(key, prefix) +
		strings.Repeat("•", n-prefix-suffix) +
		handlerutil.RuneSuffix(key, suffix)
}

// apiKeyIDs collects the non-empty ids of a key listing, for the single
// batched allowlist read behind the list's `access` field.
func apiKeyIDs(keys []*models.APIKey) []string {
	ids := make([]string, 0, len(keys))
	for _, k := range keys {
		if k != nil && k.ID != "" {
			ids = append(ids, k.ID)
		}
	}
	return ids
}

// intOrZero unwraps an optional int column, treating NULL and 0 alike: both
// mean "no limit configured".
func intOrZero(v *int) int {
	if v == nil {
		return 0
	}
	return *v
}

// stringOrEmpty unwraps an optional text column, normalizing NULL to "".
func stringOrEmpty(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

// apiKeyQuotaResetAt was the reset stamp reader. The mark is a usageHistory row
// id now (#365), and the list does not carry it: the dashboard's progress bar
// needs the spend, and the reset action reads the mark from its own response.

// HandleCreateApiKey handles POST /api/keys.
// Creates new apiKey (generates uuid if empty, or key if empty sk-...).
func (h *DashboardHandler) HandleCreateApiKey(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer r.Body.Close()

	var req struct {
		ID        string `json:"id"`
		Key       string `json:"key"`
		Name      string `json:"name"`
		MachineID string `json:"machineId"`
		// TokenQuota caps the key's cumulative prompt+completion tokens
		// (0 = no limit). It is accepted here so an operator can bound a key
		// at the moment they create it, instead of creating it unbounded and
		// then hunting for the policy dialog to set the ceiling.
		TokenQuota *int `json:"tokenQuota"`
		// ContextLimit caps the context window one request from the key may
		// use, in tokens. A separate axis from the quota, which bounds what
		// the key may spend over its whole life.
		ContextLimit *int `json:"contextLimit"`
		// F-2 per-period budget at creation (issue #2724). Pointers so an
		// omitted field falls to the configured default budget; an explicit
		// 0 / "" is a deliberate "no budget", which the default must not
		// override. Validated by the same rules the policy editor enforces
		// (validateCreateKeyBudget in apikeys_policy.go).
		LimitMicros  *int64  `json:"limitMicros"`
		BudgetPeriod *string `json:"budgetPeriod"`
	}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
	}
	// The name is trimmed and capped here for the same reason PUT caps it: it
	// rides along on every /api/keys listing and is rendered in the dashboard
	// list, so a pasted megabyte would be echoed on every call. Trimming also
	// stores a whitespace-only name as empty rather than as a row the table
	// renders blank, which is what the operator typed by accident.
	req.Name = strings.TrimSpace(req.Name)
	if len(req.Name) > maxAPIKeyNameLen {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "name is too long")
		return
	}

	// Validated before the insert, so a refused limit leaves no key behind.
	quota, err := mergeLimit(req.TokenQuota, nil)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "tokenQuota: "+err.Error())
		return
	}
	contextLimit, err := mergeLimit(req.ContextLimit, nil)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "contextLimit: "+err.Error())
		return
	}
	if err := validateCreateKeyBudget(req.LimitMicros, req.BudgetPeriod); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	if req.ID == "" {
		req.ID = uuid.New().String()
	}
	if req.Key == "" {
		req.Key = "sk-" + strings.ReplaceAll(uuid.New().String(), "-", "")
	}

	// The key, its display mask, and any initial ceilings are written
	// atomically in one transaction. If configuring the limits fails, the
	// transaction rolls back and leaves no unbounded key in the ledger.
	params := db.CreateApiKeyParams{
		ID:           req.ID,
		Key:          req.Key,
		Name:         req.Name,
		MachineID:    req.MachineID,
		KeyDisplay:   keikey.Mask(req.Key),
		TokenQuota:   quota,
		ContextLimit: contextLimit,
		LimitMicros:  req.LimitMicros,
		BudgetPeriod: req.BudgetPeriod,
	}
	if err := h.Repo.CreateApiKeyWithLimits(r.Context(), params); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"id":     req.ID,
		"key":    req.Key,
	})
}

// HandleRotateApiKey handles POST /api/keys/{id}/rotate.
//
// Rotation mints a replacement secret in place: the row keeps its id, policy,
// usage history and allowlist, so a leaked key can be replaced without
// deleting the record.
func (h *DashboardHandler) HandleRotateApiKey(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing apiKey id")
		return
	}
	existing, err := h.Repo.GetApiKeyByID(id)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if existing == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "api key not found")
		return
	}

	plaintext := "sk-" + strings.ReplaceAll(uuid.New().String(), "-", "")
	if err := h.Repo.RotateApiKeySecret(id, plaintext, keikey.Mask(plaintext)); err != nil {
		log.Error("apikeys", "rotate: store secret failed", "error", err)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// The old key is live in the auth cache for its TTL; without this the
	// leaked secret keeps working after the operator rotated it away.
	keikey.DefaultAuthCache().InvalidateByID(id)

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"id":     id,
		"key":    plaintext,
	})
}

// HandleResetApiKeyQuota handles POST /api/keys/{id}/reset-quota (#365).
//
// It gives an exhausted key a fresh token budget without deleting the usage
// history behind it: the spend a quota is measured against is summed from the
// reset stamp forward, so analytics keep every row while the limiter starts the
// key at zero on its next request. The response carries the spend the key now
// has, which is what the dashboard renders as an empty progress bar.
func (h *DashboardHandler) HandleResetApiKeyQuota(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing apiKey id")
		return
	}
	existing, err := h.Repo.GetApiKeyByID(id)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if existing == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "api key not found")
		return
	}

	mark, err := h.Repo.ResetApiKeyQuota(r.Context(), id)
	if err != nil {
		log.Error("apikeys", "quota reset failed", "error", err, "apiKeyId", id)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	used, err := h.Repo.GetApiKeyTokenUsageByID(r.Context(), id)
	if err != nil {
		// The reset itself succeeded; a failed read-back is reported as 0
		// rather than turned into a failed reset the operator would retry.
		log.Warn("apikeys", "quota reset: usage read failed", "error", err, "apiKeyId", id)
		used = 0
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"status":       "ok",
		"id":           id,
		"usedTokens":   used,
		"tokenQuota":   intOrZero(existing.TokenQuota),
		"contextLimit": intOrZero(existing.ContextLimit),
		// The mark is a usageHistory row id, so it is reported as one: a
		// timestamp here would invite callers to compare it with the
		// second-precision stamp in the history and get the boundary wrong.
		"quotaResetId": mark,
	})
}

// HandleDeleteApiKey handles DELETE /api/keys/{id}.
// Deletes client apiKey by ID.
func (h *DashboardHandler) HandleDeleteApiKey(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing apiKey id")
		return
	}

	if err := h.Repo.DeleteApiKey(id); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	// The auth cache holds the verified row for its TTL, so without this a key
	// deleted here keeps authenticating until the entry expires.
	keikey.DefaultAuthCache().InvalidateByID(id)

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "id": id})
}

// HandleToggleApiKey handles PUT /api/keys/{id}/toggle.
// Toggles isActive flag of client apiKey or sets it to specified boolean if provided.
func (h *DashboardHandler) HandleToggleApiKey(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing apiKey id")
		return
	}

	var req struct {
		IsActive *bool `json:"isActive"`
	}
	if r.Body != nil {
		body, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if len(body) > 0 {
			_ = json.Unmarshal(body, &req)
		}
	}

	var newStatus bool
	if req.IsActive != nil {
		newStatus = *req.IsActive
	} else {
		keys, err := h.Repo.GetApiKeys()
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		found := false
		for _, k := range keys {
			if k.ID == id {
				newStatus = !(k.IsActive == 1)
				found = true
				break
			}
		}
		if !found {
			handlerutil.WriteJSONError(w, http.StatusNotFound, "api key not found")
			return
		}
	}

	if err := h.Repo.SetApiKeyStatus(id, newStatus); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	// Same reason as the delete path: the cached row would otherwise keep the
	// key authenticating after it was deactivated, and deactivating is exactly
	// what an operator does when they believe a key has leaked.
	keikey.DefaultAuthCache().InvalidateByID(id)

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"status":   "ok",
		"id":       id,
		"isActive": newStatus,
	})
}
