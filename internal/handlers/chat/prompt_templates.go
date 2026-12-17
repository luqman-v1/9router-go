package chat

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"

	json "9router/proxy/internal/fastjson"

	"9router/proxy/internal/handlerutil"
)

// Prompt template expansion (issue #2706, ported from OmniRoute's
// src/lib/promptTemplateExpand.ts). Opt-in: a chat message whose whole content
// is `template://<slug>` is replaced by the stored template with its {{var}}
// slots filled from the body's template_params. Values are inserted as data in
// one pass (never re-scanned for slots), and a slot with no value is an error
// instead of being sent upstream as literal {{var}}.

const (
	// promptTemplatesEnv is this fork's switch; promptTemplatesEnvUpstream is
	// the upstream-compatible spelling accepted alongside it. The env decides
	// in both directions when set; the promptTemplatesEnabled setting decides
	// only when neither env is present.
	promptTemplatesEnv         = "9ROUTER_PROMPT_TEMPLATES"
	promptTemplatesEnvUpstream = "OMNIROUTE_PROMPT_TEMPLATES"
	// templateMarker is the plain byte gate on the raw body: a request that
	// never mentions the scheme pays one bytes.Contains, nothing else.
	templateMarker = "template://"
)

var (
	// templateRefRE matches a WHOLE content string that addresses a template.
	templateRefRE = regexp.MustCompile(`^template://([A-Za-z0-9][A-Za-z0-9._-]*)$`)
	// templateSlotRE matches one {{var}} slot; ReplaceAllStringFunc inserts
	// replacements literally, which is what keeps expansion single-pass.
	templateSlotRE = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_]*)\s*\}\}`)
)

// promptTemplateTruthy mirrors the upstream flag vocabulary.
func promptTemplateTruthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// promptTemplatesEnabled reads the live switch: env wins, settings fill in.
func (h *ChatHandler) promptTemplatesEnabled() bool {
	if v := os.Getenv(promptTemplatesEnv); v != "" {
		return promptTemplateTruthy(v)
	}
	if v := os.Getenv(promptTemplatesEnvUpstream); v != "" {
		return promptTemplateTruthy(v)
	}
	if h == nil || h.Repo == nil {
		return false
	}
	settings, err := h.Repo.GetSettings()
	if err != nil {
		return false
	}
	return settings.PromptTemplatesEnabled
}

// expandChatTemplates rewrites every template:// message of the request body.
// The returned ok=false carries a 400 message for the caller to write as an
// invalid_template error. A body with no template:// anywhere — and a disabled
// switch — comes back byte-identical.
func (h *ChatHandler) expandChatTemplates(body []byte) ([]byte, bool, string) {
	if !bytes.Contains(body, []byte(templateMarker)) {
		return body, true, ""
	}
	if !h.promptTemplatesEnabled() {
		return body, true, ""
	}

	var parsed struct {
		Messages []map[string]jsontext.Value `json:"messages"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil || len(parsed.Messages) == 0 {
		return body, true, ""
	}
	// Which message indices carry a whole-content template ref.
	type hit struct {
		index int
		slug  string
	}
	var hits []hit
	for i, message := range parsed.Messages {
		contentRaw, ok := message["content"]
		if !ok {
			continue
		}
		var content string
		if err := json.Unmarshal(contentRaw, &content); err != nil {
			continue // block-array and other non-string content never matches
		}
		if m := templateRefRE.FindStringSubmatch(content); m != nil {
			hits = append(hits, hit{index: i, slug: m[1]})
		}
	}
	if len(hits) == 0 {
		return body, true, ""
	}

	// template_params must be an object of string values when a template
	// matched; absent reads as an empty set, and the field is consumed.
	params := map[string]string{}
	if top := map[string]jsontext.Value{}; json.Unmarshal(body, &top) == nil {
		if paramsRaw, present := top["template_params"]; present {
			trimmed := bytes.TrimSpace(paramsRaw)
			if bytes.Equal(trimmed, jsontext.Value("null")) {
				return nil, false, "template_params: Expected an object of string values"
			}
			var obj map[string]jsontext.Value
			if err := json.Unmarshal(paramsRaw, &obj); err != nil {
				return nil, false, "template_params: Expected an object of string values"
			}
			for key, valueRaw := range obj {
				var value string
				if err := json.Unmarshal(valueRaw, &value); err != nil {
					return nil, false, "template_params." + key + ": Expected a string"
				}
				params[key] = value
			}
		}
	}

	expanded := make([]map[string]jsontext.Value, len(parsed.Messages))
	copy(expanded, parsed.Messages)
	for _, h2 := range hits {
		template, err := h.lookupPromptTemplate(h2.slug)
		if err != nil || template == "" {
			return nil, false, "Unknown template: " + h2.slug
		}
		content, missing := expandTemplateSlots(template, params)
		if len(missing) > 0 {
			sort.Strings(missing)
			return nil, false, "Missing template parameters: " + strings.Join(missing, ", ")
		}
		encoded, err := json.Marshal(content)
		if err != nil {
			return nil, false, "Unknown template: " + h2.slug
		}
		message := make(map[string]jsontext.Value, len(expanded[h2.index]))
		for k, v := range expanded[h2.index] {
			message[k] = v
		}
		message["content"] = jsontext.Value(encoded)
		expanded[h2.index] = message
	}

	messagesBytes, err := json.Marshal(expanded)
	if err != nil {
		return body, true, ""
	}
	top := map[string]jsontext.Value{}
	if err := json.Unmarshal(body, &top); err != nil {
		return body, true, ""
	}
	top["messages"] = jsontext.Value(messagesBytes)
	delete(top, "template_params")
	out, err := json.Marshal(top)
	if err != nil {
		return body, true, ""
	}
	return out, true, ""
}

// expandTemplateSlots fills every {{var}} slot in one pass. Inserted values
// are never re-scanned: ReplaceAllStringFunc inserts the parameter bytes as
// data, so a value that itself looks like a slot stays literal. Returns the
// sorted names of slots no parameter filled.
func expandTemplateSlots(template string, params map[string]string) (string, []string) {
	var missing []string
	seen := map[string]bool{}
	out := templateSlotRE.ReplaceAllStringFunc(template, func(slot string) string {
		name := strings.TrimSpace(templateSlotRE.FindStringSubmatch(slot)[1])
		value, ok := params[name]
		if !ok {
			if !seen[name] {
				seen[name] = true
				missing = append(missing, name)
			}
			return slot
		}
		return value
	})
	return out, missing
}

// lookupPromptTemplate reads the slug's active template content; an empty
// string means the slug is unknown.
func (h *ChatHandler) lookupPromptTemplate(slug string) (string, error) {
	if h.Repo == nil {
		return "", nil
	}
	row, err := h.Repo.GetActivePromptTemplate(context.Background(), slug)
	if err != nil {
		return "", err
	}
	if row == nil {
		return "", nil
	}
	return row.Content, nil
}

// expandChatTemplatesOr400 is the entry-point glue: a no-op unless a template
// ref is present and the switch is on, and a written 400 when expansion
// refuses. Reports whether the request may continue.
func (h *ChatHandler) expandChatTemplatesOr400(w http.ResponseWriter, body []byte) ([]byte, bool) {
	out, ok, errMsg := h.expandChatTemplates(body)
	if ok {
		return out, true
	}
	handlerutil.WriteJSONErrorType(w, http.StatusBadRequest, "invalid_request_error", "invalid_template", errMsg)
	return nil, false
}
