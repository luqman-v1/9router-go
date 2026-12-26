package dashboard

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode"

	"9router/proxy/internal/handlers/chat"

	"github.com/go-chi/chi/v5"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
)

func (h *DashboardHandler) HandleGetJailbreak(w http.ResponseWriter, r *http.Request) {
	doc, err := h.Repo.GetJailbreakDoc()
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, doc)
}

const maxJailbreakBodyBytes = 512 * 1024

func (h *DashboardHandler) HandlePutJailbreak(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxJailbreakBodyBytes+1))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var doc db.JailbreakDoc
	if err := json.Unmarshal(body, &doc); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(body, &fields)
	if doc.ID == "" {
		doc.ID = "default"
	}
	existing, found, err := h.Repo.LookupJailbreakPreset(doc.ID)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if found {
		mergeJailbreakPresetUpdate(&doc, existing, fields)
	}
	// Reject a bad keyword or exclude here so the operator sees 400 with the
	// reason, not a 500 from the storage layer.
	if err := validateJailbreakRules(&doc); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := h.Repo.SaveJailbreakDoc(&doc); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "doc": doc})
}

// mergeJailbreakPresetUpdate carries every field the request did not send
// across from the stored preset. The dashboard submits partial documents (the
// editor names only the fields its form shows), so an omitted field must keep
// its stored value instead of being zeroed: ownership markers
// (syncOrigin/syncPath), placement (position/mode), arrangement (order),
// explicit enable switch, prompt metadata and the store-owned timestamps.
// Explicit values, including false and empty lists/strings, still win.
func mergeJailbreakPresetUpdate(dst, existing *db.JailbreakDoc, fields map[string]json.RawMessage) {
	if existing == nil {
		return
	}
	omitted := func(key string) bool {
		_, ok := fields[key]
		return !ok
	}
	if omitted("id") {
		dst.ID = existing.ID
	}
	if omitted("name") {
		dst.Name = existing.Name
	}
	if omitted("prompt") {
		dst.Prompt = existing.Prompt
	}
	if omitted("geminiSafety") {
		dst.GeminiSafety = existing.GeminiSafety
	}
	if omitted("source") {
		dst.Source = existing.Source
	}
	if omitted("kind") {
		dst.Kind = existing.Kind
	}
	if omitted("keywords") {
		dst.Keywords = existing.Keywords
	}
	if omitted("excludes") {
		dst.Excludes = existing.Excludes
	}
	if omitted("position") {
		dst.Position = existing.Position
	}
	if omitted("mode") {
		dst.Mode = existing.Mode
	}
	if omitted("enabled") {
		dst.Enabled = existing.Enabled
	}
	if omitted("order") {
		dst.Order = existing.Order
	}
	if omitted("syncOrigin") {
		dst.SyncOrigin = existing.SyncOrigin
	}
	if omitted("syncPath") {
		dst.SyncPath = existing.SyncPath
	}
	if omitted("updatedAt") {
		dst.UpdatedAt = existing.UpdatedAt
	}
	if existing.CreatedAt != "" {
		dst.CreatedAt = existing.CreatedAt
	}
}

func (h *DashboardHandler) HandleListJailbreakPresets(w http.ResponseWriter, r *http.Request) {
	presets, err := h.Repo.ListJailbreakPresets()
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, presets)
}

func (h *DashboardHandler) HandlePutJailbreakPreset(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxJailbreakBodyBytes+1))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var doc db.JailbreakDoc
	if err := json.Unmarshal(body, &doc); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(body, &fields)
	if doc.ID == "" {
		base := doc.Name
		if base == "" {
			base = doc.Source
		}
		doc.ID = slugify(base)
	}
	existing, found, err := h.Repo.LookupJailbreakPreset(doc.ID)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if found {
		mergeJailbreakPresetUpdate(&doc, existing, fields)
	}
	if doc.Name == "" {
		if doc.Source != "" {
			doc.Name = doc.Source
		} else {
			doc.Name = doc.ID
		}
	}
	if err := validateJailbreakRules(&doc); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := h.Repo.SaveJailbreakPreset(&doc); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "preset": doc})
}

func (h *DashboardHandler) HandleDeleteJailbreakPreset(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing preset id")
		return
	}
	if err := h.Repo.DeleteJailbreakPreset(id); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

func validateJailbreakRules(doc *db.JailbreakDoc) error {
	keywords, err := db.NormalizeJailbreakKeywords(doc.Keywords)
	if err != nil {
		return err
	}
	excludes, err := db.NormalizeJailbreakKeywords(doc.Excludes)
	if err != nil {
		return err
	}
	doc.Keywords, doc.Excludes = keywords, excludes
	switch doc.Position {
	case "", "system", "append":
	default:
		return fmt.Errorf("unknown position %q: want \"system\", \"append\" or empty for the legacy prepend", doc.Position)
	}
	switch doc.Mode {
	case "", "chat":
	default:
		return fmt.Errorf("unknown mode %q: want \"chat\" or empty for a system prompt", doc.Mode)
	}
	// Mode "chat" with Position "append" IS rejected: chat mode has no system
	// prompt to order, so "append" would silently do nothing and an operator
	// reading the library would believe the prompt lands after their system
	// text. Every other combination is coherent — "" and "system" are the same
	// pair of placements.
	if doc.Mode == "chat" && doc.Position == "append" {
		return fmt.Errorf("mode \"chat\" has no system prompt to append to; leave position empty or use \"system\"")
	}
	return nil
}

func (h *DashboardHandler) HandleGetJailbreakExcludes(w http.ResponseWriter, r *http.Request) {
	excludes, err := h.Repo.GetJailbreakExcludes()
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if excludes == nil {
		excludes = []db.JailbreakKeyword{}
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"excludes": excludes})
}

func (h *DashboardHandler) HandlePutJailbreakExcludes(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxJailbreakBodyBytes+1))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var req struct {
		Excludes []db.JailbreakKeyword `json:"excludes"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	excludes, err := db.NormalizeJailbreakKeywords(req.Excludes)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := h.Repo.SaveJailbreakExcludes(excludes); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "excludes": excludes})
}

func slugify(s string) string {
	s = strings.TrimSuffix(s, ".md")
	s = strings.TrimSuffix(s, ".markdown")
	s = strings.TrimSuffix(s, ".txt")
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		} else if b.Len() > 0 && !strings.HasSuffix(b.String(), "-") {
			b.WriteRune('-')
		}
	}
	res := strings.Trim(b.String(), "-")
	if res == "" {
		return fmt.Sprintf("preset-%d", time.Now().UnixNano())
	}
	return res
}

func (h *DashboardHandler) HandleExplainJailbreak(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 4*1024))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var req struct {
		ID       string `json:"id"`
		APIKeyID string `json:"apiKeyId"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	id := strings.TrimSpace(req.ID)
	if id == "" || len(id) > 300 {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid model id")
		return
	}
	if len(req.APIKeyID) > 100 {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid api key id")
		return
	}
	match, err := h.Repo.ExplainJailbreakDoc(strings.TrimSpace(req.APIKeyID), id)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, match)
}

func (h *DashboardHandler) HandleDuplicateJailbreakPreset(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing preset id")
		return
	}
	// LookupJailbreakPreset distinguishes an absent row from a stored preset
	// whose prompt is empty; GetJailbreakPreset returned an empty document for
	// both, letting a missing source duplicate into a blank preset.
	src, found, err := h.Repo.LookupJailbreakPreset(id)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !found {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "preset not found")
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 4*1024))
	var req struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body, &req)

	newID := strings.TrimSpace(req.ID)
	if newID == "" {
		base := src.ID
		if base == "" {
			base = slugify(src.Name)
		}
		newID = base + "-copy"
		for n := 2; ; n++ {
			_, exists, err := h.Repo.LookupJailbreakPreset(newID)
			if err != nil {
				handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}
			if !exists {
				break
			}
			newID = fmt.Sprintf("%s-copy-%d", base, n)
		}
	} else {
		if newID == src.ID {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "duplicate id must differ from the source")
			return
		}
		_, exists, err := h.Repo.LookupJailbreakPreset(newID)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if exists {
			handlerutil.WriteJSONError(w, http.StatusConflict, fmt.Sprintf("preset %q already exists", newID))
			return
		}
	}
	if newID == src.ID {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "duplicate id must differ from the source")
		return
	}
	name := src.Name
	if name == "" {
		name = src.Source
	}
	if name == "" {
		name = src.ID
	}
	clone := &db.JailbreakDoc{
		ID:           newID,
		Name:         name + " (copy)",
		Prompt:       src.Prompt,
		GeminiSafety: src.GeminiSafety,
		Source:       src.Source,
		Kind:         src.Kind,
		Keywords:     append([]db.JailbreakKeyword(nil), src.Keywords...),
		Excludes:     append([]db.JailbreakKeyword(nil), src.Excludes...),
		Position:     src.Position,
		Mode:         src.Mode,
	}
	if src.Enabled != nil {
		enabled := *src.Enabled
		clone.Enabled = &enabled
	}
	if err := h.Repo.SaveJailbreakPreset(clone); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "preset": clone})
}

func (h *DashboardHandler) HandleJailbreakUsage(w http.ResponseWriter, r *http.Request) {
	usage, err := h.Repo.JailbreakUsage()
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"usage": usage})
}

// HandlePreviewJailbreak shows the outbound chat messages one request would
// carry after the resolved preset is applied — prepended as a system prompt,
// appended as a system message, or added as a trailing user turn for chat
// mode — with the client's original messages kept in order. POST
// /api/jailbreak/preview with {"id":"providerx/deepseek-4-pro","messages":[…]}. An
// optional apiKeyId scopes resolution to that client key.
//
// It is a pure function of the resolver plus the supplied messages — nothing is
// forwarded, no upstream is contacted, and the request body is bounded like
// every other jailbreak write.
func (h *DashboardHandler) HandlePreviewJailbreak(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxJailbreakBodyBytes))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var req struct {
		ID       string           `json:"id"`
		APIKeyID string           `json:"apiKeyId"`
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	id := strings.TrimSpace(req.ID)
	if id == "" || len(id) > 300 {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid model id")
		return
	}
	// The preview is scoped to the request it is building: what this client
	// key would carry. An "apiKeyId" in the body resolves under that key's
	// scope, so the same body shown for two different keys is two bodies.
	match, err := h.Repo.ExplainJailbreakDoc(strings.TrimSpace(req.APIKeyID), id)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	reqMsgs := req.Messages
	if reqMsgs == nil {
		reqMsgs = []map[string]any{}
	}
	msgs := make([]any, 0, len(reqMsgs)+1)
	for _, m := range reqMsgs {
		msgs = append(msgs, m)
	}
	out := map[string]any{
		"injected": match.Injected,
		"reason":   match.Reason,
		"messages": reqMsgs,
	}
	if match.Injected && match.PresetID != "" {
		var doc *db.JailbreakDoc
		if match.Reason == "variant" {
			variant, err := h.Repo.GetVariant(r.Context(), match.PresetID)
			if err != nil {
				handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}
			if variant != nil {
				doc = &db.JailbreakDoc{ID: variant.Name, Name: variant.Name, Prompt: variant.Prompt}
			}
		} else {
			doc, err = h.Repo.GetJailbreakPreset(match.PresetID)
			if err != nil {
				handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
		if doc != nil && doc.Prompt != "" {
			name := doc.Name
			if name == "" {
				name = match.PresetName
			}
			out["presetId"] = doc.ID
			out["presetName"] = name
			out["prompt"] = doc.Prompt
			body := map[string]any{"messages": msgs}
			// Reuse the chat lane's placement/mode logic so append, system and
			// chat-mode presets preview the body a live request would carry.
			chat.InjectJailbreakPrompt(body, doc)
			injected, _ := body["messages"].([]any)
			injectedMsgs := make([]map[string]any, 0, len(injected))
			for _, m := range injected {
				if mm, ok := m.(map[string]any); ok {
					injectedMsgs = append(injectedMsgs, mm)
				}
			}
			out["messages"] = injectedMsgs
		}
	}
	handlerutil.WriteJSON(w, http.StatusOK, out)
}

func (h *DashboardHandler) HandleReorderJailbreakPresets(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 16*1024))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var req struct {
		Order []string `json:"order"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(req.Order) == 0 {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing order")
		return
	}
	if len(req.Order) > 200 {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "too many presets")
		return
	}
	if err := h.Repo.ReorderJailbreakPresets(req.Order); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *DashboardHandler) HandleJailbreakModelCatalog(w http.ResponseWriter, r *http.Request) {
	chatH := chat.NewChatHandler(h.Repo, nil)
	result := chatH.BuildModelsListResult(r.Context(), chat.ListModeCatalog)
	ids := make([]string, 0, len(result.Models))
	for _, m := range result.Models {
		if m.ID == "" {
			continue
		}
		ids = append(ids, m.ID)
	}
	sort.Strings(ids)
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"models": ids})
}

func (h *DashboardHandler) HandleDeleteJailbreakModel(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 4*1024))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.ID) == "" || len(req.ID) > 300 {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid model id")
		return
	}
	if err := h.Repo.DeleteJailbreakModel(req.ID); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "id": req.ID})
}
