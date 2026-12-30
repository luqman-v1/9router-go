package executor

import "strings"

// claudeImageBlock converts one OpenAI `image_url` content part into the block
// the Claude Messages API defines for an image:
//
//	{"type":"image_url","image_url":{"url":"data:image/png;base64,..."}}
//	  -> {"type":"image","source":{"type":"base64","media_type":"image/png","data":"..."}}
//	{"type":"image_url","image_url":{"url":"https://..."}}
//	  -> {"type":"image","source":{"type":"url","url":"https://..."}}
//
// `image_url` may be the object form or a bare string (some clients send it).
// ok is false when the URL is neither a base64 data URI nor http(s), which
// Claude has no way to represent. Mirrors upstream
// open-sse/translator/request/openai-to-claude.js (IMAGE_URL branch).
func claudeImageBlock(part map[string]any) (block map[string]any, ok bool) {
	var url string
	switch u := part["image_url"].(type) {
	case string:
		url = u
	case map[string]any:
		url, _ = u["url"].(string)
	}
	url = strings.TrimSpace(url)

	if rest, found := strings.CutPrefix(url, "data:"); found {
		// The media type runs up to the FIRST ';' and what follows must be exactly
		// "base64", as in upstream's /^data:([^;]+);base64,([\s\S]+)$/. A
		// parameter such as ";charset=utf-8" would otherwise end up inside
		// media_type, which Anthropic rejects: the 400 this conversion removes,
		// reached through the other door.
		meta, data, found := strings.Cut(rest, ",")
		mediaType, params, _ := strings.Cut(meta, ";")
		if !found || params != "base64" || mediaType == "" || data == "" {
			return nil, false
		}
		return map[string]any{
			"type": "image",
			"source": map[string]any{
				"type":       "base64",
				"media_type": mediaType,
				"data":       data,
			},
		}, true
	}
	if strings.HasPrefix(url, "https://") || strings.HasPrefix(url, "http://") {
		return map[string]any{
			"type":   "image",
			"source": map[string]any{"type": "url", "url": url},
		}, true
	}
	return nil, false
}

func convertClaudeImageParts(content any) any {
	parts, ok := content.([]any)
	if !ok {
		return content
	}
	changed := false
	for _, p := range parts {
		if m, isMap := p.(map[string]any); isMap && m["type"] == "image_url" {
			changed = true
			break
		}
	}
	if !changed {
		return content
	}
	out := make([]any, 0, len(parts))
	for _, p := range parts {
		m, isMap := p.(map[string]any)
		if !isMap || m["type"] != "image_url" {
			out = append(out, p)
			continue
		}
		if block, ok := claudeImageBlock(m); ok {
			out = append(out, block)
		}
	}
	return out
}

const imageEmptiedMarker = "\x00imageEmptied"

func emptiedByImageDrop(before, after any) bool {
	in, ok := before.([]any)
	if !ok || len(in) == 0 {
		return false
	}
	out, ok := after.([]any)
	return ok && len(out) == 0
}

func dropImageEmptiedMessages(messages []map[string]any) []map[string]any {
	kept := make([]map[string]any, 0, len(messages))
	for _, m := range messages {
		if m[imageEmptiedMarker] != nil {
			continue
		}
		kept = append(kept, m)
	}
	if len(kept) == 0 {
		for _, m := range messages {
			delete(m, imageEmptiedMarker)
		}
		return messages
	}
	for _, m := range kept {
		delete(m, imageEmptiedMarker)
	}
	return kept
}
