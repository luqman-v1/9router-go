package dashboard

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"strings"

	"9router/proxy/internal/db"
)

func validateCustomModelExtraBody(body []byte, data map[string]any, key string) error {
	row := customModelRow(data)
	if row == nil {
		return nil
	}
	v, present := row["extraBody"]
	if !present {
		return nil
	}
	if v == nil || v == "" {
		delete(row, "extraBody")
		return nil
	}
	if !db.ExtraBodyProviderAllowed(customModelProvider(row, key)) {
		return db.ErrExtraBodyProvider
	}
	raw := rawExtraBody(body)
	if _, err := db.ParseExtraBody(raw); err != nil {
		return err
	}
	row["extraBody"] = raw
	return nil
}

func customModelProvider(row map[string]any, key string) string {
	if p, ok := row["providerAlias"].(string); ok && p != "" {
		return p
	}
	if alias, _, found := strings.Cut(key, "|"); found {
		return alias
	}
	return ""
}

func rawExtraBody(body []byte) jsontext.Value {
	var envelope struct {
		ExtraBody jsontext.Value `json:"extraBody"`
		Value     jsontext.Value `json:"value"`
	}
	_ = json.Unmarshal(body, &envelope) // body already decoded once by the caller
	inner := envelope.Value
	if inner.Kind() == '"' {
		var s string
		if json.Unmarshal(inner, &s) == nil {
			inner = jsontext.Value(s)
		}
	}
	if inner.Kind() == '{' {
		var row struct {
			ExtraBody jsontext.Value `json:"extraBody"`
		}
		if json.Unmarshal(inner, &row) == nil {
			return row.ExtraBody
		}
	}
	return envelope.ExtraBody
}

func customModelRow(data map[string]any) map[string]any {
	value, ok := data["value"]
	if !ok {
		return data
	}
	switch v := value.(type) {
	case map[string]any:
		return v
	case string:
		var row map[string]any
		if err := json.Unmarshal([]byte(v), &row); err != nil || row == nil {
			return nil
		}
		if _, has := row["extraBody"]; !has {
			return nil
		}
		data["value"] = row
		return row
	}
	return nil
}
