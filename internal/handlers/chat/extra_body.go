package chat

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"sync"

	"9router/proxy/internal/db"
	"9router/proxy/internal/log"
)

var extraBodySkipWarn sync.Once

func (h *ChatHandler) applyCustomExtraBody(body []byte, provider, model string) []byte {
	if resolveProviderAlias(provider) != db.ExtraBodyProvider {
		return body
	}
	extra := h.Repo.CustomModelExtraBody(db.ExtraBodyProvider, model)
	if len(extra) == 0 {
		return body
	}
	out, err := mergeExtraBody(body, extra)
	if err != nil {
		logExtraBodySkip(model, err)
		return body
	}
	return out
}

func logExtraBodySkip(model string, err error) {
	logged := false
	extraBodySkipWarn.Do(func() {
		logged = true
		log.Warn("extra-body", "client body not mergeable; extraBody skipped", "model", model, "error", err)
	})
	if !logged {
		log.Debug("extra-body", "client body not mergeable; extraBody skipped", "model", model, "error", err)
	}
}

func mergeExtraBody(body []byte, extra map[string]jsontext.Value) ([]byte, error) {
	// jsontext.Value keeps untouched members byte-exact (no float64 rounding).
	var m map[string]jsontext.Value
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, err
	}
	if m == nil {
		return nil, db.ErrExtraBodyNotObject
	}
	// The index already filters, but merge re-validates: nothing outside the
	// allowlist is ever forwarded, whatever fed this map.
	for key, value := range db.FilterExtraBody(extra) {
		m[key] = value
	}
	return json.Marshal(m, json.Deterministic(true))
}
