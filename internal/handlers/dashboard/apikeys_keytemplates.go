package dashboard

import (
	json "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/models"
)

// Key Templates (issue #2707) — the named-template lifecycle beside the
// per-key policy editor, ported from OmniRoute's key-templates: an operator
// snapshots a live key's governance columns into a named template, previews
// what a policy normalizes to, and creates templates from a policy body or
// from a key. A template is a value, not a link: editing or deleting a key
// never changes a template, and creating a template never touches a key.
//
// Like plans.go, this file is a sibling of apikeys_policy.go on purpose: the
// policy columns a key carries are edited there, the named snapshots live
// here, and the two must not collide.

const (
	// maxKeyTemplateNameLen and maxKeyTemplateDescriptionLen are OmniRoute's
	// template bounds: the name rides on every listing, the description is
	// display text only.
	maxKeyTemplateNameLen        = 200
	maxKeyTemplateDescriptionLen = 2000
	// keyTemplateMaxTTLOnceSeconds caps a relative lifetime at ten years,
	// OmniRoute's expiry bound: a template meant to outlive its operator is
	// a mistake the operator should make loudly.
	keyTemplateMaxTTLOnceSeconds = 315_360_000
)

// keyTemplateWarning is one non-fatal observation about a snapshot: what it
// means, and whether the operator must acknowledge it before a create
// carrying it is accepted (409 ACKNOWLEDGEMENT_REQUIRED otherwise).
type keyTemplateWarning struct {
	Code                    string `json:"code"`
	Message                 string `json:"message"`
	RequiresAcknowledgement bool   `json:"requiresAcknowledgement"`
}

// keyTemplateIssue is one structured problem with a policy: where it sits,
// what it is, and whether it blocks. Reference issues (a planId the plan
// table no longer resolves) are reported, never a 500.
type keyTemplateIssue struct {
	Path     string `json:"path"`
	Code     string `json:"code"`
	Message  string `json:"message"`
	Blocking bool   `json:"blocking"`
}

func keyTemplateWarn(code, message string, ack bool) keyTemplateWarning {
	return keyTemplateWarning{Code: code, Message: message, RequiresAcknowledgement: ack}
}

func keyTemplateIssuef(path, code, message string, blocking bool) keyTemplateIssue {
	return keyTemplateIssue{Path: path, Code: code, Message: message, Blocking: blocking}
}

// keyTemplatePolicyDoc is the template policy shape: every axis
// HandleUpdateApiKey edits, all fields present so a policy is always complete
// and never depends on server-side defaults. schemaVersion gates the shape.
type keyTemplatePolicyDoc struct {
	SchemaVersion  int                     `json:"schemaVersion"`
	RateLimit      keyTemplatePolicyRate   `json:"rateLimit"`
	TokenQuota     int                     `json:"tokenQuota"`
	QueueTimeoutMs int                     `json:"queueTimeoutMs"`
	Budget         keyTemplatePolicyBudget `json:"budget"`
	ContextLimit   int                     `json:"contextLimit"`
	Expiry         keyTemplatePolicyExpiry `json:"expiry"`
	// PlanID is a reference, not a value: a template holding a plan the plan
	// table no longer has is still storable and usable (a key created from
	// it reads as unplanned), so the stale reference is reported as a
	// non-blocking issue instead of refused.
	PlanID string `json:"planId,omitempty"`
	// AllowedModels is the allowlist snapshot. Empty means "no restriction",
	// the same semantics the key's own table has.
	AllowedModels []string `json:"allowedModels"`
}

type keyTemplatePolicyRate struct {
	RPM         int `json:"rpm"`
	TPM         int `json:"tpm"`
	RPH         int `json:"rph"`
	RPD         int `json:"rpd"`
	Concurrency int `json:"concurrency"`
}

type keyTemplatePolicyBudget struct {
	LimitMicros int64  `json:"limitMicros"`
	LimitTokens int64  `json:"limitTokens"`
	Period      string `json:"period"`
	AlertPct    int    `json:"alertPct"`
	HardCutoff  bool   `json:"hardCutoff"`
}

// keyTemplatePolicyExpiry is OmniRoute's relative-lifetime shape: a stored
// fixed date is stale the moment it passes, so a snapshot converts it to a
// lifetime counted from creation and warns about the conversion.
type keyTemplatePolicyExpiry struct {
	Mode       string `json:"mode"` // "none" | "relative"
	TTLSeconds int64  `json:"ttlSeconds,omitempty"`
}

// keyTemplateView is the wire shape of one stored template. Policy is the
// parsed document: a stored row that does not parse (or names a version this
// build does not speak) errors before it becomes a view, which the LIST
// handler turns into an `unreadable` entry instead of a 500.
type keyTemplateView struct {
	ID          string               `json:"id"`
	Name        string               `json:"name"`
	Description string               `json:"description"`
	Policy      keyTemplatePolicyDoc `json:"policy"`
	SourceKeyID string               `json:"sourceKeyId"`
	CreatedAt   string               `json:"createdAt"`
	UpdatedAt   string               `json:"updatedAt"`
}

func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// snapshotKeyTemplatePolicy captures one key's governance columns into a
// template policy, port of OmniRoute's snapshotToTemplatePolicy for the axes
// this fork carries. Expiry becomes a relative lifetime with warnings; the
// key's name, note and metadata are annotations about that key, not policy,
// and are deliberately not captured (OmniRoute's never-captured list).
func snapshotKeyTemplatePolicy(key *models.APIKey, allowedModels []string, now time.Time) (keyTemplatePolicyDoc, []keyTemplateWarning) {
	warnings := []keyTemplateWarning{}
	doc := keyTemplatePolicyDoc{
		SchemaVersion: 1,
		RateLimit: keyTemplatePolicyRate{
			RPM:         derefInt(key.RateLimitRPM),
			TPM:         derefInt(key.RateLimitTPM),
			RPH:         derefInt(key.RateLimitRPH),
			RPD:         derefInt(key.RateLimitRPD),
			Concurrency: derefInt(key.RateLimitConcurrency),
		},
		TokenQuota:     derefInt(key.TokenQuota),
		QueueTimeoutMs: derefInt(key.QueueTimeoutMs),
		ContextLimit:   derefInt(key.ContextLimit),
		Budget: keyTemplatePolicyBudget{
			LimitMicros: key.LimitMicros,
			LimitTokens: key.LimitTokens,
			// An unset period reads as the engine's monthly fallback, so
			// the snapshot names it instead of storing an empty string.
			Period:     key.BudgetPeriod,
			AlertPct:   key.AlertPct,
			HardCutoff: key.HardCutoff,
		},
		Expiry: keyTemplatePolicyExpiry{Mode: "none"},
	}
	if doc.Budget.Period == "" {
		doc.Budget.Period = db.PlanPeriodMonthly
	}
	if allowedModels == nil {
		allowedModels = []string{}
	}
	doc.AllowedModels = allowedModels

	// Expiry: a fixed date becomes a lifetime from the key's creation. An
	// already-expired source key warns loudly (keys from the template get a
	// fresh lifetime, not a dead one); a date whose TTL cannot be derived
	// leaves the template without expiry and demands acknowledgement.
	expiresAt := ""
	if key.ExpiresAt != nil {
		expiresAt = *key.ExpiresAt
	}
	if expiresAt != "" {
		expires, err := time.Parse(time.RFC3339, expiresAt)
		if err != nil {
			warnings = append(warnings, keyTemplateWarn("EXPIRY_NOT_DERIVABLE",
				"The source expiry cannot be expressed as a lifetime. The template has no expiry; set one in the editor if needed.", true))
		} else {
			if !expires.After(now) {
				warnings = append(warnings, keyTemplateWarn("KEY_EXPIRED",
					"The source key has expired. Keys created from the template get a fresh lifetime.", true))
			}
			ttl := int64(0)
			if created, err := time.Parse(time.RFC3339, key.CreatedAt); err == nil {
				ttl = int64(expires.Sub(created).Round(time.Second).Seconds())
			}
			if ttl > 0 {
				doc.Expiry = keyTemplatePolicyExpiry{Mode: "relative", TTLSeconds: ttl}
				warnings = append(warnings, keyTemplateWarn("EXPIRY_CONVERTED_TO_RELATIVE",
					"The fixed expiry date becomes a lifetime of "+strconv.FormatInt(ttl, 10)+" seconds from creation.", false))
			} else {
				doc.Expiry = keyTemplatePolicyExpiry{Mode: "none"}
				warnings = append(warnings, keyTemplateWarn("EXPIRY_NOT_DERIVABLE",
					"The source expiry cannot be expressed as a lifetime. The template has no expiry; set one in the editor if needed.", true))
			}
		}
	}
	return doc, warnings
}

// normalizeKeyTemplatePolicy validates a submitted policy and returns the
// normalized document plus its issues. A blocking issue refuses the request
// (400 VALIDATION_FAILED); a non-blocking one (a stale reference) rides
// along in the response body.
func (h *DashboardHandler) normalizeKeyTemplatePolicy(doc keyTemplatePolicyDoc) (keyTemplatePolicyDoc, []keyTemplateIssue) {
	issues := []keyTemplateIssue{}
	add := func(path, message string) {
		issues = append(issues, keyTemplateIssuef(path, "INVALID_FIELD", message, true))
	}
	if doc.SchemaVersion != 1 {
		add("policy.schemaVersion", "schemaVersion must be 1")
	}
	rate := doc.RateLimit
	for name, value := range map[string]int{
		"rpm": rate.RPM, "tpm": rate.TPM, "rph": rate.RPH, "rpd": rate.RPD, "concurrency": rate.Concurrency,
	} {
		if value < 0 {
			add("policy.rateLimit."+name, name+" must be zero (unlimited) or a positive count")
		}
	}
	if doc.TokenQuota < 0 {
		add("policy.tokenQuota", "tokenQuota must be zero (unlimited) or a positive count")
	}
	if doc.QueueTimeoutMs < 0 {
		add("policy.queueTimeoutMs", "queueTimeoutMs must be zero or a positive count")
	}
	if doc.ContextLimit < 0 {
		add("policy.contextLimit", "contextLimit must be zero (model default) or a positive count")
	}
	if doc.Budget.LimitMicros < 0 || doc.Budget.LimitTokens < 0 {
		add("policy.budget.limitMicros", "budget limits must be zero (unlimited) or positive")
	}
	if doc.Budget.Period == "" {
		doc.Budget.Period = db.PlanPeriodMonthly
	} else if !db.IsValidPlanPeriod(doc.Budget.Period) {
		add("policy.budget.period", "budget period must be daily, weekly, monthly or total")
	}
	if doc.Budget.AlertPct < 0 || doc.Budget.AlertPct > 100 {
		add("policy.budget.alertPct", "alertPct must be between 0 and 100")
	}
	switch doc.Expiry.Mode {
	case "none":
	case "relative":
		if doc.Expiry.TTLSeconds <= 0 || doc.Expiry.TTLSeconds > keyTemplateMaxTTLOnceSeconds {
			add("policy.expiry.ttlSeconds", "ttlSeconds must be a positive lifetime of at most ten years")
		}
	default:
		add("policy.expiry.mode", "expiry mode must be none or relative")
	}
	if doc.PlanID != "" {
		if _, err := h.Repo.GetPlan(doc.PlanID); err != nil {
			issues = append(issues, keyTemplateIssuef("policy.planId", "UNKNOWN_PLAN",
				"the referenced plan no longer exists; keys created from the template read as unplanned", false))
		}
	}
	patterns, err := validateModelAllowlist(cleanModelPatterns(doc.AllowedModels))
	if err != nil {
		add("policy.allowedModels", err.Error())
	} else {
		doc.AllowedModels = patterns
	}
	if doc.AllowedModels == nil {
		doc.AllowedModels = []string{}
	}
	return doc, issues
}

// keyTemplateReferenceIssues reports the stale references a normalized or
// snapshotted policy carries. The validation path already checks planId for
// submitted policies; snapshots skip the blocking checks (the key's stored
// columns were validated when they were written) and only need the refs.
func (h *DashboardHandler) keyTemplateReferenceIssues(doc keyTemplatePolicyDoc) []keyTemplateIssue {
	issues := []keyTemplateIssue{}
	if doc.PlanID != "" {
		if _, err := h.Repo.GetPlan(doc.PlanID); err != nil {
			issues = append(issues, keyTemplateIssuef("policy.planId", "UNKNOWN_PLAN",
				"the referenced plan no longer exists; keys created from the template read as unplanned", false))
		}
	}
	return issues
}

// keyTemplateToView parses a stored row into the wire shape. A corrupt or
// unsupported policy is an error the LIST caller turns into an `unreadable`
// entry, so one bad row never hides the others.
func keyTemplateToView(stored db.KeyTemplate) (keyTemplateView, error) {
	var doc keyTemplatePolicyDoc
	if err := json.Unmarshal([]byte(stored.Policy), &doc); err != nil {
		return keyTemplateView{}, errors.New("stored template policy is unreadable")
	}
	if doc.SchemaVersion != 1 {
		return keyTemplateView{}, errors.New("unsupported stored template version")
	}
	return keyTemplateView{
		ID:          stored.ID,
		Name:        stored.Name,
		Description: stored.Description,
		Policy:      doc,
		SourceKeyID: stored.SourceKeyID,
		CreatedAt:   stored.CreatedAt,
		UpdatedAt:   stored.UpdatedAt,
	}, nil
}

// writeKeyTemplateError emits the structured error body OmniRoute's template
// failure shape carries: {error, code, warnings?, issues?}.
func writeKeyTemplateError(w http.ResponseWriter, status int, code, message string, warnings []keyTemplateWarning, issues []keyTemplateIssue) {
	body := map[string]any{"error": message, "code": code}
	if warnings != nil {
		body["warnings"] = warnings
	}
	if issues != nil {
		body["issues"] = issues
	}
	handlerutil.WriteJSON(w, status, body)
}

// HandleListKeyTemplates handles GET /api/key-templates → {templates, unreadable}.
func (h *DashboardHandler) HandleListKeyTemplates(w http.ResponseWriter, r *http.Request) {
	stored, err := h.Repo.ListKeyTemplates()
	if err != nil {
		writeKeyTemplateError(w, http.StatusInternalServerError, "STORAGE_FAILED", "failed to list key templates", nil, nil)
		return
	}
	templates := make([]keyTemplateView, 0, len(stored))
	unreadable := make([]map[string]any, 0)
	for _, row := range stored {
		view, err := keyTemplateToView(row)
		if err != nil {
			unreadable = append(unreadable, map[string]any{
				"id": row.ID, "name": row.Name, "code": "VALIDATION_FAILED",
			})
			continue
		}
		templates = append(templates, view)
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"templates": templates, "unreadable": unreadable})
}

// HandlePreviewKeyTemplate handles POST /api/key-templates/preview. A policy
// body comes back normalized with its issues; a fromKeyId comes back as the
// snapshot a create would take. No key is created and no template stored.
func (h *DashboardHandler) HandlePreviewKeyTemplate(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeKeyTemplateError(w, http.StatusBadRequest, "VALIDATION_FAILED", "failed to read body", nil, nil)
		return
	}
	defer func() { _ = r.Body.Close() }()

	var req struct {
		FromKeyID string                `json:"fromKeyId"`
		Policy    *keyTemplatePolicyDoc `json:"policy"`
	}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			writeKeyTemplateError(w, http.StatusBadRequest, "VALIDATION_FAILED", "invalid JSON", nil, nil)
			return
		}
	}
	switch {
	case req.Policy != nil:
		doc, issues := h.normalizeKeyTemplatePolicy(*req.Policy)
		if hasBlockingKeyTemplateIssue(issues) {
			writeKeyTemplateError(w, http.StatusBadRequest, "VALIDATION_FAILED", "The policy is invalid", nil, issues)
			return
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"policy": doc, "warnings": []keyTemplateWarning{}, "issues": issues,
		})
	case req.FromKeyID != "":
		h.previewKeyTemplateFromKey(w, r, req.FromKeyID)
	default:
		writeKeyTemplateError(w, http.StatusBadRequest, "VALIDATION_FAILED",
			"Provide exactly one of policy or fromKeyId", nil, nil)
	}
}

// previewKeyTemplateFromKey answers the snapshot a create-from-key would
// take, including its warnings and reference issues.
func (h *DashboardHandler) previewKeyTemplateFromKey(w http.ResponseWriter, r *http.Request, keyID string) {
	doc, warnings, status, code, err := h.snapshotKeyPolicyForTemplate(keyID)
	if err != nil {
		writeKeyTemplateError(w, status, code, err.Error(), nil, nil)
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"policy":   doc,
		"warnings": warnings,
		"issues":   h.keyTemplateReferenceIssues(doc),
	})
}

// snapshotKeyPolicyForTemplate loads one key and snapshots its policy.
// status/code carry the HTTP answer for the two refusable shapes: an unknown
// key (404 KEY_NOT_FOUND) and a storage failure (500).
func (h *DashboardHandler) snapshotKeyPolicyForTemplate(keyID string) (keyTemplatePolicyDoc, []keyTemplateWarning, int, string, error) {
	key, err := h.Repo.GetApiKeyByID(keyID)
	if err != nil {
		return keyTemplatePolicyDoc{}, nil, http.StatusInternalServerError, "STORAGE_FAILED", errors.New("failed to read the source key")
	}
	if key == nil {
		return keyTemplatePolicyDoc{}, nil, http.StatusNotFound, "KEY_NOT_FOUND", errors.New("key not found")
	}
	allowed, err := h.Repo.GetAllowedModels(keyID)
	if err != nil {
		return keyTemplatePolicyDoc{}, nil, http.StatusInternalServerError, "STORAGE_FAILED", errors.New("failed to read the source key's model allowlist")
	}
	doc, warnings := snapshotKeyTemplatePolicy(key, allowed, time.Now())
	return doc, warnings, 0, "", nil
}

// HandleCreateKeyTemplate handles POST /api/key-templates. The body either
// carries a policy or names a source key (fromKeyId) to snapshot; exactly one
// of the two. acknowledge lists the warning codes the operator has accepted,
// and a from-key create holding unacknowledged warnings is refused with 409.
func (h *DashboardHandler) HandleCreateKeyTemplate(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeKeyTemplateError(w, http.StatusBadRequest, "VALIDATION_FAILED", "failed to read body", nil, nil)
		return
	}
	defer func() { _ = r.Body.Close() }()

	var req struct {
		Name        string                `json:"name"`
		Description string                `json:"description"`
		FromKeyID   string                `json:"fromKeyId"`
		Acknowledge []string              `json:"acknowledge"`
		Policy      *keyTemplatePolicyDoc `json:"policy"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		writeKeyTemplateError(w, http.StatusBadRequest, "VALIDATION_FAILED", "invalid JSON", nil, nil)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeKeyTemplateError(w, http.StatusBadRequest, "VALIDATION_FAILED", "Name is required", nil, nil)
		return
	}
	if len(name) > maxKeyTemplateNameLen {
		writeKeyTemplateError(w, http.StatusBadRequest, "VALIDATION_FAILED", "name is too long", nil, nil)
		return
	}
	description := strings.TrimSpace(req.Description)
	if len(description) > maxKeyTemplateDescriptionLen {
		writeKeyTemplateError(w, http.StatusBadRequest, "VALIDATION_FAILED", "description is too long", nil, nil)
		return
	}
	// Exactly one source: a policy or a key, never both, never neither.
	if (req.Policy == nil) == (req.FromKeyID == "") {
		writeKeyTemplateError(w, http.StatusBadRequest, "VALIDATION_FAILED",
			"Provide exactly one of policy or fromKeyId", nil, nil)
		return
	}
	if len(req.Acknowledge) > 0 && req.FromKeyID == "" {
		writeKeyTemplateError(w, http.StatusBadRequest, "VALIDATION_FAILED",
			"acknowledge is only accepted with fromKeyId", nil, nil)
		return
	}

	var (
		policyBytes []byte
		warnings    []keyTemplateWarning
		issues      []keyTemplateIssue
	)
	if req.Policy != nil {
		doc, normIssues := h.normalizeKeyTemplatePolicy(*req.Policy)
		if hasBlockingKeyTemplateIssue(normIssues) {
			writeKeyTemplateError(w, http.StatusBadRequest, "VALIDATION_FAILED", "The policy is invalid", nil, normIssues)
			return
		}
		raw, err := json.Marshal(doc)
		if err != nil {
			writeKeyTemplateError(w, http.StatusInternalServerError, "STORAGE_FAILED", "failed to encode the policy", nil, nil)
			return
		}
		policyBytes, warnings, issues = raw, []keyTemplateWarning{}, normIssues
	} else {
		doc, snapWarnings, status, code, err := h.snapshotKeyPolicyForTemplate(req.FromKeyID)
		if err != nil {
			writeKeyTemplateError(w, status, code, err.Error(), nil, nil)
			return
		}
		// A warning that demands acknowledgement blocks the save until the
		// operator lists its code in acknowledge (OmniRoute
		// ACKNOWLEDGEMENT_REQUIRED).
		acknowledged := make(map[string]bool, len(req.Acknowledge))
		for _, code := range req.Acknowledge {
			acknowledged[code] = true
		}
		pending := make([]keyTemplateWarning, 0)
		for _, warning := range snapWarnings {
			if warning.RequiresAcknowledgement && !acknowledged[warning.Code] {
				pending = append(pending, warning)
			}
		}
		if len(pending) > 0 {
			writeKeyTemplateError(w, http.StatusConflict, "ACKNOWLEDGEMENT_REQUIRED",
				"Acknowledge before saving: "+strings.Join(pendingCodes(pending), ", "), pending, nil)
			return
		}
		raw, err := json.Marshal(doc)
		if err != nil {
			writeKeyTemplateError(w, http.StatusInternalServerError, "STORAGE_FAILED", "failed to encode the policy", nil, nil)
			return
		}
		policyBytes, warnings, issues = raw, snapWarnings, h.keyTemplateReferenceIssues(doc)
	}

	view, status, code, message := h.storeKeyTemplate(name, description, string(policyBytes), req.FromKeyID)
	if status != 0 {
		writeKeyTemplateError(w, status, code, message, nil, nil)
		return
	}
	handlerutil.WriteJSON(w, http.StatusCreated, map[string]any{
		"template": view, "warnings": warnings, "issues": issues,
	})
}

func hasBlockingKeyTemplateIssue(issues []keyTemplateIssue) bool {
	for _, issue := range issues {
		if issue.Blocking {
			return true
		}
	}
	return false
}

func pendingCodes(warnings []keyTemplateWarning) []string {
	codes := make([]string, 0, len(warnings))
	for _, warning := range warnings {
		codes = append(codes, warning.Code)
	}
	return codes
}

// storeKeyTemplate inserts the row and reads it back as the wire shape. The
// name conflict is the typed 409-class storage error. message carries the
// HTTP body text (not an error value, so the display wording is free to be
// a sentence).
func (h *DashboardHandler) storeKeyTemplate(name, description, policyJSON, sourceKeyID string) (keyTemplateView, int, string, string) {
	id := uuid.New().String()
	err := h.Repo.CreateKeyTemplate(db.KeyTemplate{
		ID:          id,
		Name:        name,
		Description: description,
		Policy:      policyJSON,
		SourceKeyID: sourceKeyID,
	})
	if err != nil {
		if errors.Is(err, db.ErrKeyTemplateNameConflict) {
			return keyTemplateView{}, http.StatusConflict, "TEMPLATE_NAME_CONFLICT",
				"A template named \"" + name + "\" already exists"
		}
		return keyTemplateView{}, http.StatusInternalServerError, "STORAGE_FAILED", "failed to create key template"
	}
	stored, err := h.Repo.GetKeyTemplate(id)
	if err != nil || stored == nil {
		return keyTemplateView{}, http.StatusInternalServerError, "STORAGE_FAILED", "failed to read the new template"
	}
	view, err := keyTemplateToView(*stored)
	if err != nil {
		return keyTemplateView{}, http.StatusInternalServerError, "STORAGE_FAILED", "stored template policy is unreadable"
	}
	return view, 0, "", ""
}
