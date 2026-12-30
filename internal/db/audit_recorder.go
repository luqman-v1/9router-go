package db

import (
	"encoding/base64"

	"9router/proxy/internal/audit"
	"9router/proxy/internal/vault"
)

func (r *Repo) SetAuditRecorder(rec *audit.Recorder) {
	if rec == nil {
		r.auditRecorder.Store((*audit.Recorder)(nil))
		return
	}
	// Store a non-nil *audit.Recorder pointer. Storing the typed nil directly
	// is indistinguishable from a missing value on Load, so the nil case goes
	// through the explicit branch above.
	r.auditRecorder.Store(rec)
}

func (r *Repo) AuditRecorder() *audit.Recorder {
	v, _ := r.auditRecorder.Load().(*audit.Recorder)
	return v
}

func (r *Repo) GetAuditRetentionDays() int {
	raw, err := r.GetSettingsRaw()
	if err != nil || raw == nil {
		return 0
	}
	switch v := raw["audit_retention_days"].(type) {
	case int:
		if v < 0 {
			return 0
		}
		return v
	case int64:
		if v < 0 {
			return 0
		}
		return int(v)
	case float64:
		if v < 0 {
			return 0
		}
		return int(v)
	}
	return 0
}

func (r *Repo) AuditChainKey() ([]byte, bool) {
	raw, err := r.GetSettingsRaw()
	if err != nil || raw == nil {
		return nil, false
	}
	s, ok := raw["audit_chain_key"].(string)
	if !ok || s == "" {
		return nil, false
	}
	key, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(key) != vault.KeySize {
		return nil, false
	}
	return key, true
}

func (r *Repo) SetAuditChainKey(key []byte) error {
	return r.UpdateSettingsRaw(map[string]any{
		"audit_chain_key": base64.StdEncoding.EncodeToString(key),
	})
}
