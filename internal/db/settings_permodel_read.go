package db

func (r *Repo) PerModelRateLimit() *PerModelRateLimitSettings {
	if c := r.settingsCache.Load(); c != nil {
		return c.value.PerModelRateLimit
	}
	// Cache cold: one parse populates it, and the chat path is not the first
	// reader in practice — the boot sequence reads settings before serving.
	s, err := r.GetSettings()
	if err != nil || s == nil {
		return nil
	}
	return s.PerModelRateLimit
}
