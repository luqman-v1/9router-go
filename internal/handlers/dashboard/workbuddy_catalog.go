package dashboard

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"9router/proxy/internal/providers"
)

// WorkBuddy model discovery.
//
// WorkBuddy (Tencent) publishes no /models route: probed live, every
// candidate path answers 404, like CodeBuddy. Its authenticated /v3/config
// carries the account's catalogue under data.models — an array, or an
// id-keyed object — together with the tags that mark a model as media-only.
// Upstream mirrors the same route (decolua/9router 91c02d64,
// src/app/api/providers/[id]/models/route.js workbuddy branch).
//
// The catalogue is per-account, so unlike CodeBuddy it has no built-in list
// to fall back to: an unreachable config is reported as an error rather
// than answered with a roster the account may not have.
const workbuddyCatalogTimeout = 15 * time.Second

// workbuddyMediaOnlyTags are the tags that mark a non-chat surface. A model
// whose tags are all media-only is not offered to a chat client (upstream
// MEDIA_ONLY_TAGS).
var workbuddyMediaOnlyTags = map[string]bool{
	"text-to-image": true, "image-to-image": true,
	"text-to-video": true, "image-to-video": true,
}

// workbuddyModelItem is one catalogue row as the dashboard serves it.
type workbuddyModelItem struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// fetchWorkbuddyModels reads the account's live catalogue from /v3/config.
func fetchWorkbuddyModels(ctx context.Context, data string) ([]workbuddyModelItem, error) {
	token := workbuddyTokenFromData(data)
	if token == "" {
		return nil, fmt.Errorf("no WorkBuddy credential on this connection")
	}
	ctx, cancel := context.WithTimeout(ctx, workbuddyCatalogTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, providers.WorkBuddyConfigURL(), nil)
	if err != nil {
		return nil, err
	}
	headers := providers.WorkBuddyClientHeaders()
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := workbuddyCatalogClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("WorkBuddy config returned HTTP %d", resp.StatusCode)
	}
	return parseWorkbuddyCatalog(raw), nil
}

var workbuddyCatalogClient = &http.Client{Timeout: workbuddyCatalogTimeout}

// parseWorkbuddyCatalog reads data.models in both spellings the gateway
// uses: a plain array, or an object keyed by model id (upstream
// normalizeWorkbuddyModels).
func parseWorkbuddyCatalog(raw []byte) []workbuddyModelItem {
	var envelope struct {
		Data struct {
			Models any `json:"models"`
		} `json:"data"`
		Models any `json:"models"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return nil
	}
	payload := envelope.Data.Models
	if payload == nil {
		payload = envelope.Models
	}
	var list []map[string]any
	if json.Unmarshal(workbuddyReMarshal(payload), &list) == nil {
		return workbuddyItemsFrom(list)
	}
	var keyed map[string]map[string]any
	if json.Unmarshal(workbuddyReMarshal(payload), &keyed) == nil {
		items := make([]map[string]any, 0, len(keyed))
		for id, value := range keyed {
			row := map[string]any{}
			for k, v := range value {
				row[k] = v
			}
			if _, has := row["id"]; !has {
				row["id"] = id
			}
			items = append(items, row)
		}
		return workbuddyItemsFrom(items)
	}
	return nil
}

// workbuddyReMarshal re-encodes one decoded value so either catalogue
// spelling (array or id-keyed object) can be decoded into its own shape.
func workbuddyReMarshal(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}

// workbuddyItemsFrom drops the media-only rows and fills in display names.
func workbuddyItemsFrom(rows []map[string]any) []workbuddyModelItem {
	out := make([]workbuddyModelItem, 0, len(rows))
	for _, row := range rows {
		if isWorkbuddyMediaOnly(row) {
			continue
		}
		id := workbuddyStringField(row, "id", "model")
		if id == "" {
			continue
		}
		out = append(out, workbuddyModelItem{
			ID:   id,
			Name: workbuddyStringFieldDefault(row, id, "name", "displayName"),
		})
	}
	return out
}

// isWorkbuddyMediaOnly reports whether every tag on a row is a media-only
// tag: the gateway lists image and video surfaces in the same config, and a
// chat client can call none of them.
func isWorkbuddyMediaOnly(row map[string]any) bool {
	tags, ok := row["tags"].([]any)
	if !ok || len(tags) == 0 {
		return false
	}
	for _, raw := range tags {
		tag, ok := raw.(string)
		if !ok || !workbuddyMediaOnlyTags[tag] {
			return false
		}
	}
	return true
}

func workbuddyStringField(row map[string]any, keys ...string) string {
	for _, key := range keys {
		if v, ok := row[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// workbuddyStringFieldDefault is workbuddyStringField with an explicit
// fallback, for the rows that carry no display name at all.
func workbuddyStringFieldDefault(row map[string]any, fallback string, keys ...string) string {
	if v := workbuddyStringField(row, keys...); v != "" {
		return v
	}
	return fallback
}

// workbuddyTokenFromData reads the WorkBuddy credential out of a connection
// data blob: accessToken for the device-flow login, apiKey for a pasted key.
func workbuddyTokenFromData(data string) string {
	if strings.TrimSpace(data) == "" {
		return ""
	}
	var blob struct {
		AccessToken string `json:"accessToken"`
		APIKey      string `json:"apiKey"`
	}
	if json.Unmarshal([]byte(data), &blob) != nil {
		return ""
	}
	if blob.AccessToken != "" {
		return blob.AccessToken
	}
	return blob.APIKey
}
