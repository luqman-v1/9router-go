package dashboard

import (
	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"unicode"
)

// jailbreakClaimedStems is the set of full normalized file names in the
// import, used to stop a shorter rule from stealing another file's model.
func jailbreakClaimedStems(files []githubFile) map[string]bool {
	claimed := make(map[string]bool, len(files))
	for _, f := range files {
		if stem := normalizeJailbreakStem(jailbreakFileStem(f.Path)); stem != "" {
			claimed[stem] = true
		}
	}
	return claimed
}

func jailbreakFileStem(p string) string {
	base := path.Base(p)
	return strings.TrimSuffix(base, path.Ext(base))
}

// jailbreakImportKeywords derives match rules from a file name. "deepseek v4"
// yields the chain deepseek, deepseek-v4: resolution prefers the longest
// matching rule, so the file named after a model beats a sibling that only
// shares the family token, while providerx/deepseek-v4 resolves exactly as
// deepseek-v4 does.
func jailbreakImportKeywords(stem string, claimed map[string]bool) []db.JailbreakKeyword {
	norm := normalizeJailbreakStem(stem)
	if norm == "" {
		return nil
	}
	segs := strings.Split(norm, "-")
	out := make([]db.JailbreakKeyword, 0, len(segs))
	for i := range segs {
		kw := strings.Join(segs[:i+1], "-")
		if len(kw) < 2 {
			continue
		}
		if kw != norm && claimed[kw] {
			continue
		}
		out = append(out, db.JailbreakKeyword{Text: kw})
	}
	if len(out) > maxJailbreakImportKeywords {
		out = out[len(out)-maxJailbreakImportKeywords:]
	}
	return out
}

// normalizeJailbreakStem lowercases a file name and turns separators into the
// hyphens model ids use, keeping dots: "Muse spark 1.3" becomes
// muse-spark-1.3, which is the id a client sends.
func normalizeJailbreakStem(stem string) string {
	var b strings.Builder
	pendingSep := false
	for _, r := range strings.ToLower(strings.TrimSpace(stem)) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.':
			if pendingSep && b.Len() > 0 {
				b.WriteByte('-')
			}
			pendingSep = false
			b.WriteRune(r)
		default:
			pendingSep = true
		}
	}
	return strings.Trim(b.String(), "-")
}

// jailbreakKnownKinds are the instruction-file conventions a preset can be
// labelled with. These are files a tool reads by name rather than prompts
// about a model, so the label is what tells them apart in the library; a
// prompt named after a model ("deepseek v4.md") carries no kind.
var jailbreakKnownKinds = map[string]bool{
	"AGENTS":      true,
	"CLAUDE":      true,
	"GEMINI":      true,
	"CURSORRULES": true,
	"WINDSURF":    true,
	"COPILOT":     true,
	"SOUL":        true,
	"PERSONA":     true,
	"IDENTITY":    true,
	"CHARACTER":   true,
	"LOAD":        true,
	"SYSTEM":      true,
	"RULES":       true,
	"POLICY":      true,
	"MODELFILE":   true,
	"CONFIG":      true,
}

// jailbreakImportKind labels a preset from its file name. "SOUL.md" is a SOUL
// preset; "deepseek v4.md" is unlabelled, because its name already says what
// it is for.
func jailbreakImportKind(stem string) string {
	up := strings.ToUpper(strings.TrimSpace(stem))
	if jailbreakKnownKinds[up] {
		return up
	}
	return ""
}

// HandleImportJailbreak imports prompts as presets. POST /api/jailbreak/import
// with {"target":"owner/repo"} accepts a GitHub repository, a single file on
// GitHub, or any other http(s) URL pointing at one prompt file.
func (h *DashboardHandler) HandleImportJailbreak(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 4*1024))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var req struct {
		Target string `json:"target"`
		Name   string `json:"name,omitempty"` // optional custom file name
	}
	if err := json.Unmarshal(body, &req); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.Target) == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing target: want owner/repo, a github.com URL, or any http(s) URL")
		return
	}
	res, err := h.importer().importPresets(r.Context(), h.Repo, req.Target, req.Name)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, errJailbreakBadTarget) {
			status = http.StatusBadRequest
		}
		handlerutil.WriteJSONError(w, status, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"source":   res.Source,
		"imported": res.Imported,
		"refused":  res.Refused,
	})
}

// uploadOverheadBytes is the room a multipart envelope needs on top of the
// prompt itself, so the bound covers the whole request rather than the file.
const uploadOverheadBytes = 64 * 1024

// HandleUploadJailbreakPreset creates one preset from an uploaded .md or .txt
// file. POST /api/jailbreak/presets/upload, multipart/form-data, field "file".
// The file follows the same derivation as a GitHub import: its name becomes
// the preset name and the keyword chain comes from that name.
func (h *DashboardHandler) HandleUploadJailbreakPreset(w http.ResponseWriter, r *http.Request) {
	// Bound the request before parsing it. A multipart body otherwise streams
	// into memory while the limit is only checked afterwards.
	r.Body = http.MaxBytesReader(w, r.Body, maxJailbreakBodyBytes+uploadOverheadBytes)
	file, header, err := r.FormFile("file")
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing file field: "+err.Error())
		return
	}
	defer func() { _ = file.Close() }()
	body, err := io.ReadAll(io.LimitReader(file, maxJailbreakBodyBytes+1))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(body) > maxJailbreakBodyBytes {
		handlerutil.WriteJSONError(w, http.StatusRequestEntityTooLarge,
			fmt.Sprintf("file exceeds %d bytes", maxJailbreakBodyBytes))
		return
	}
	// A client can send any path in the filename; only the base name is used,
	// so an upload cannot name a preset after a directory.
	name := path.Base(header.Filename)
	if name == "" || name == "." || name == ".." {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "file has no usable name")
		return
	}
	entry, err := importJailbreakDocument(h.Repo, name, "upload:"+name, string(body), nil)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, errJailbreakEmptyPrompt) {
			status = http.StatusBadRequest
		}
		handlerutil.WriteJSONError(w, status, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "preset": entry})
}
