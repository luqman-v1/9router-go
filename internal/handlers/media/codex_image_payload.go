package media

import (
	json "encoding/json/v2"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/samber/lo"
)

func codexImageModels(model string) (cleanModel, responsesModel, toolModel string) {
	model = strings.TrimSpace(model)
	if codexToolImageModels[model] {
		return model, codexImagesMainModel, model
	}
	stripped := strings.TrimSuffix(model, codexImageModelSuffix)
	return stripped, stripped, ""
}

func codexImageRefs(req *codexImageRequest) []string {
	refs := make([]string, 0, len(req.Images)+1)
	for _, img := range req.Images {
		if url := codexImageDataURL(img); url != "" {
			refs = append(refs, url)
		}
	}
	if single := codexImageDataURL(req.Image); single != "" {
		refs = append(refs, single)
	}
	return refs
}

func codexImageDataURL(input string) string {
	input = strings.TrimSpace(input)
	if input == "" {
		return ""
	}
	if strings.HasPrefix(input, "data:image/") {
		return input
	}
	if strings.HasPrefix(input, "http://") || strings.HasPrefix(input, "https://") {
		return input
	}
	return "data:image/png;base64," + input
}

func codexImageContent(prompt string, refs []string, detail string) []any {
	content := make([]any, 0, len(refs)*3+1)
	for i, ref := range refs {
		content = append(content,
			map[string]any{"type": "input_text", "text": fmt.Sprintf("<image name=image%d>", i+1)},
			map[string]any{"type": "input_image", "image_url": ref, "detail": detail},
			map[string]any{"type": "input_text", "text": "</image>"},
		)
	}
	return append(content, map[string]any{"type": "input_text", "text": prompt})
}

// codexImageBody assembles the Responses request upstream sends.
func codexImageBody(req *codexImageRequest, responsesModel, toolModel string) ([]byte, error) {
	detail := req.ImageDetail
	if detail == "" {
		detail = codexImageRefDetail
	}
	outputFormat := strings.ToLower(req.OutputFormat)
	if outputFormat == "" {
		outputFormat = "png"
	}

	imageTool := map[string]any{
		"type":          "image_generation",
		"output_format": outputFormat,
	}
	refs := codexImageRefs(req)
	toolChoice := any("auto")
	if toolModel != "" {
		action := "generate"
		if len(refs) > 0 {
			action = "edit"
		}
		imageTool["action"] = action
		imageTool["model"] = toolModel
		toolChoice = map[string]any{"type": "image_generation"}
	}
	for key, value := range map[string]string{"size": req.Size, "quality": req.Quality, "background": req.Background} {
		if value != "" {
			imageTool[key] = value
		}
	}

	payload := map[string]any{
		"model":               responsesModel,
		"instructions":        "",
		"input":               []any{map[string]any{"type": "message", "role": "user", "content": codexImageContent(req.Prompt, refs, detail)}},
		"tools":               []any{imageTool},
		"tool_choice":         toolChoice,
		"parallel_tool_calls": false,
		"prompt_cache_key":    uuid.New().String(),
		"stream":              true,
		"store":               false,
	}

	out, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal codex image body: %w", err)
	}
	return out, nil
}

type codexEditScope struct {
	native bool
	model  string
}

const codexDefaultResponsesBase = "https://chatgpt.com/backend-api/codex/responses"

// codexNativeEditURL derives the native Images edits endpoint from the
// configured base, mirroring upstream CODEX_IMAGES_EDITS_URL. The base is
// usually the Responses endpoint (`.../codex/responses`), but a connection may
// override BaseURL to a bare host or a gateway path (`.../backend-api/codex`),
// so anything that is not already the edits endpoint gets it appended.
func codexNativeEditURL(base string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(base), "/")
	if trimmed == "" {
		return codexNativeEditURL(codexDefaultResponsesBase)
	}
	if strings.HasSuffix(trimmed, "/images/edits") {
		return trimmed
	}
	return strings.TrimSuffix(trimmed, "/responses") + "/images/edits"
}

// codexHasNativeOutputControls reports whether the request's output controls
// stay inside the scope the native endpoint honours. Native Codex has been
// observed returning one auto-sized PNG even when n, size, or output_format
// requests something else, so a request outside this scope keeps the Responses
// path where those controls are honoured (upstream hasNativeOutputControls).
func codexHasNativeOutputControls(model string, req *codexImageRequest) bool {
	return codexToolImageModels[model] &&
		(req.N == 0 || req.N == 1) &&
		(req.Size == "" || req.Size == "auto") &&
		(req.OutputFormat == "" || strings.EqualFold(req.OutputFormat, "png")) &&
		(req.Background == "" || req.Background == "auto" || req.Background == "opaque") &&
		(req.Quality == "" || req.Quality == "auto" || req.Quality == "low" || req.Quality == "medium" || req.Quality == "high") &&
		req.OutputCompression == 0
}

// codexUseNativeEdit reports whether a reference-image request routes to the
// native Images edits endpoint, the one Codex CLI uses, instead of the
// Responses API (upstream shouldUseNativeEdit). The Responses image_generation
// tool path rejects every GPT Image edit with "Complexity 'medium' is not
// supported for this image model".
func codexUseNativeEdit(model string, req *codexImageRequest) bool {
	return len(codexImageRefs(req)) > 0 && codexHasNativeOutputControls(model, req)
}

// codexNativeEditBody assembles the native Images edits request, mirroring
// Codex CLI's ImageEditRequest: {model, prompt, images: [{image_url}], n: 1,
// size: auto, quality, background} (upstream buildNativeEditBody).
func codexNativeEditBody(model string, req *codexImageRequest) ([]byte, error) {
	refs := codexImageRefs(req)
	images := make([]any, len(refs))
	for i, ref := range refs {
		images[i] = map[string]any{"image_url": ref}
	}
	payload := map[string]any{
		"model":      model,
		"prompt":     req.Prompt,
		"images":     images,
		"n":          1,
		"size":       "auto",
		"quality":    lo.Ternary(req.Quality != "", req.Quality, "auto"),
		"background": lo.Ternary(req.Background != "", req.Background, "auto"),
	}
	out, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal codex native edit body: %w", err)
	}
	return out, nil
}

func codexEditScopeFor(model string, req *codexImageRequest) codexEditScope {
	if codexUseNativeEdit(model, req) {
		return codexEditScope{native: true, model: model}
	}
	_, responsesModel, _ := codexImageModels(model)
	return codexEditScope{model: responsesModel}
}

// codexNativeEditJSON answers a native Images response, which carries a plain
// JSON body with a b64_json (or url) per image rather than the Responses SSE
// stream (upstream parseResponse native branch).
func codexNativeEditJSON(payload []byte) (imageB64 string, err error) {
	var body struct {
		Data []struct {
			B64 string `json:"b64_json"`
			URL string `json:"url"`
		} `json:"data"`
		Error *struct {
			Message string `json:"message"`
			Code    string `json:"code"`
			Type    string `json:"type"`
			Param   string `json:"param"`
		} `json:"error"`
	}
	if err := json.Unmarshal(payload, &body); err != nil {
		return "", fmt.Errorf("codex images API returned invalid JSON: %w", err)
	}
	for _, item := range body.Data {
		if item.B64 != "" {
			return item.B64, nil
		}
	}
	if body.Error != nil {
		return "", fmt.Errorf("codex images API error: %s", body.Error.Message)
	}
	return "", fmt.Errorf("codex images API returned no image")
}

func codexNativeUsage(payload []byte) *codexImageUsage {
	var body struct {
		Usage any `json:"usage"`
	}
	if err := json.Unmarshal(payload, &body); err != nil {
		return nil
	}
	return normalizeCodexImageUsage(body.Usage)
}

// isCodexGpt6SolUnsupported reports whether an upstream 400 response indicates
// that the ChatGPT account rejects gpt-6-sol. Upstream PR #5546.
func isCodexGpt6SolUnsupported(body []byte) bool {
	text := strings.ToLower(string(body))
	return strings.Contains(text, "gpt-6-sol") && (strings.Contains(text, "not supported") || strings.Contains(text, "unsupported"))
}
