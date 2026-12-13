package media

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlerutil"
)

// handleUcWebImage serves /v1/images/generations for uc-web.
func (h *MediaHandler) handleUcWebImage(w http.ResponseWriter, r *http.Request, body []byte, modelInfo *chat.ModelInfo) error {
	var req struct {
		Prompt     string `json:"prompt"`
		Model      string `json:"model"`
		Size       string `json:"size"`
		Resolution string `json:"resolution"`
	}
	_ = json.Unmarshal(body, &req)
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return fmt.Errorf("missing required field: prompt")
	}
	model := modelInfo.Model
	if model == "" {
		model = req.Model
		model = strings.TrimPrefix(model, "uc-web/")
		model = strings.TrimPrefix(model, "uc/")
	}
	if model == "" || model == "uc-web" || model == "uc" {
		model = ucDefaultImage
	}
	spec, known := ucImageCatalog[model]
	if !known {
		return ucFail(400, "Unknown UC image model %q — see the provider's model list", model)
	}

	b64, mime, err := h.withUcSession(r.Context(), func(session *ucSession) (string, string, error) {
		headers := map[string]string{
			"Authorization": "Bearer " + session.jwt,
			"Origin":        ucOrigin,
			"Referer":       ucOrigin + "/",
			"Content-Type":  "application/json",
		}
		payload := map[string]any{
			"prompt":         prompt,
			"mode":           ucImageMode,
			"model_version":  spec.upstream(model),
			"m_n_user":       true,
			"moderationMode": ucModeration,
			"country":        ucCountry,
			"vdiscount":      false,
		}
		for k, v := range ucAspectFor(req.Size, spec.Aspects) {
			payload[k] = v
		}
		if len(spec.Resolutions) > 0 {
			want := strings.ToLower(req.Resolution)
			resolution := spec.Resolutions[0]
			for _, candidate := range spec.Resolutions {
				if candidate == want {
					resolution = want
					break
				}
			}
			payload["resolution"] = resolution
		}
		resultURL, timeout, err := ucPostJSON(r.Context(), ucImageURL, headers, payload)
		if err != nil {
			return "", "", err
		}
		if err := ucPollResult(r.Context(), resultURL, timeout); err != nil {
			return "", "", ucFail(504, "%s", err.Error())
		}
		return ucDownload(r.Context(), resultURL)
	})
	if err != nil {
		return err
	}
	return writeUcMediaJSON(w, b64, mime)
}

// handleUcWebVideo serves /v1/videos/generations for uc-web. Text-to-video
// posts a null media blob; image-to-video uploads the input image through the
// signed-URL endpoint first.
func (h *MediaHandler) handleUcWebVideo(w http.ResponseWriter, r *http.Request, body []byte, modelInfo *chat.ModelInfo) error {
	var req struct {
		Prompt     string   `json:"prompt"`
		Model      string   `json:"model"`
		Size       string   `json:"size"`
		Seconds    any      `json:"seconds"`
		Resolution string   `json:"resolution"`
		Image      string   `json:"image"`
		Images     []string `json:"images"`
	}
	_ = json.Unmarshal(body, &req)
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return fmt.Errorf("missing required field: prompt")
	}
	model := modelInfo.Model
	if model == "" {
		model = req.Model
		model = strings.TrimPrefix(model, "uc-web/")
		model = strings.TrimPrefix(model, "uc/")
	}
	if model == "" {
		model = ucDefaultVideo
	}
	spec, known := ucVideoCatalog[model]
	if !known {
		return ucFail(400, "Unknown UC video model %q — see the provider's model list", model)
	}
	inputImage := req.Image
	if inputImage == "" && len(req.Images) > 0 {
		inputImage = req.Images[0]
	}
	if inputImage != "" && !spec.I2V {
		return ucFail(400, "UC video model %q does not accept an input image", model)
	}
	if inputImage == "" && !spec.T2V {
		return ucFail(400, "UC video model %q requires an input image", model)
	}
	seconds := 5
	if s, err := toPositiveInt(req.Seconds); err == nil {
		seconds = s
	} else if len(spec.Seconds) > 0 {
		seconds = spec.Seconds[0]
	}

	b64, mime, err := h.withUcSession(r.Context(), func(session *ucSession) (string, string, error) {
		headers := map[string]string{
			"Authorization": "Bearer " + session.jwt,
			"Origin":        ucOrigin,
			"Referer":       ucOrigin + "/",
			"Content-Type":  "application/json",
		}
		videoResolution := "480p"
		if len(spec.Resolutions) > 0 {
			videoResolution = spec.Resolutions[0]
			for _, candidate := range spec.Resolutions {
				if candidate == req.Resolution {
					videoResolution = req.Resolution
					break
				}
			}
		}
		payload := map[string]any{
			"prompt":                  prompt,
			"media_blob_name":         nil,
			"num_frames":              seconds*16 + 1,
			"frames_per_second":       16,
			"num_inference_steps":     30,
			"guide_scale":             5,
			"shift":                   5,
			"aspect_ratio":            ucVideoAspect(spec),
			"pro_mode":                model == "wan-3.0-uncensored-pro",
			"turbo":                   model == "turbo",
			"resolution":              videoResolution,
			"sora_resolution":         videoResolution,
			"end_frame_blob_name":     nil,
			"model":                   model,
			"seconds":                 seconds,
			"video_to_video_duration": seconds,
			"vdiscount":               false,
		}

		if inputImage != "" {
			if session.uid == "" {
				return "", "", ucFail(401, "Could not derive the account uid — re-paste the full Cookie header")
			}
			imageBytes, err := ucResolveImageBytes(r.Context(), inputImage)
			if err != nil {
				return "", "", err
			}
			var signed struct {
				SignedURL string `json:"signed_url"`
				BlobName  string `json:"blob_name"`
			}
			if err := ucPostJSONInto(r.Context(), ucSignedURL, headers, map[string]any{
				"content_type":    "image/png",
				"user_identifier": session.uid,
			}, &signed); err != nil {
				return "", "", err
			}
			if signed.SignedURL == "" || signed.BlobName == "" {
				return "", "", ucFail(502, "UC signed-url response missing signed_url or blob_name")
			}
			putReq, err := http.NewRequestWithContext(r.Context(), http.MethodPut, signed.SignedURL, bytes.NewReader(imageBytes))
			if err != nil {
				return "", "", err
			}
			putReq.Header.Set("Content-Type", "image/png")
			putResp, err := ucHTTPClient.Do(putReq)
			if err != nil {
				return "", "", ucFail(502, "UC input-image upload failed: %v", err)
			}
			_ = putResp.Body.Close()
			if putResp.StatusCode != http.StatusOK {
				return "", "", ucFail(putResp.StatusCode, "UC input-image upload failed (HTTP %d)", putResp.StatusCode)
			}
			payload["media_blob_name"] = signed.BlobName
		}

		resultURL, timeout, err := ucPostJSON(r.Context(), ucVideoURL, headers, payload)
		if err != nil {
			return "", "", err
		}
		if err := ucPollResult(r.Context(), resultURL, timeout); err != nil {
			return "", "", ucFail(504, "%s", err.Error())
		}
		return ucDownload(r.Context(), resultURL)
	})
	if err != nil {
		return err
	}
	return writeUcMediaJSON(w, b64, mime)
}

// ucVideoAspect picks the video aspect for the model's allowed list.
func ucVideoAspect(spec ucVideoModel) string {
	for _, aspect := range spec.Aspects {
		if aspect == "auto" {
			return "auto"
		}
	}
	if len(spec.Aspects) > 0 {
		return spec.Aspects[0]
	}
	return "9:16"
}

// writeUcMediaJSON answers in the OpenAI media shape with one b64 artifact.
func writeUcMediaJSON(w http.ResponseWriter, b64, mime string) error {
	entry := map[string]any{"b64_json": b64}
	if mime != "" {
		entry["mime_type"] = mime
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	out, err := json.Marshal(map[string]any{
		"created": time.Now().Unix(),
		"data":    []any{entry},
	})
	if err != nil {
		return err
	}
	_, _ = w.Write(out)
	return nil
}

func toPositiveInt(v any) (int, error) {
	switch n := v.(type) {
	case float64:
		if n > 0 {
			return int(n), nil
		}
	case int:
		if n > 0 {
			return n, nil
		}
	case string:
		if parsed, err := strconv.Atoi(n); err == nil && parsed > 0 {
			return parsed, nil
		}
	}
	return 0, errors.New("not a positive number")
}

// writeUcMediaError answers with the typed status a ucMediaError carries, or
// 502 for any other failure shape.
func writeUcMediaError(w http.ResponseWriter, err error) {
	var ucErr *ucMediaError
	if errors.As(err, &ucErr) {
		handlerutil.WriteJSONError(w, ucErr.status, ucErr.message)
		return
	}
	handlerutil.WriteJSONError(w, http.StatusBadGateway, err.Error())
}

// ValidateUcWebCookie probes a pasted Cookie header by minting a Clerk
// session from it: the same first step every media request takes, without
// spending a generation.
func ValidateUcWebCookie(ctx context.Context, apiKey string) (valid bool, message string) {
	if _, err := ucMintSession(ctx, apiKey); err != nil {
		return false, err.Error()
	}
	return true, ""
}
