package app

import (
	"9router/proxy/internal/db"
	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
)

func installModelCapsOverrideLoader(repo *db.Repo) {
	if repo == nil {
		return
	}
	providers.InstallModelCapsOverrideLoader(func() (map[string]string, error) {
		rows, err := repo.AllModelCapOverrides()
		if err != nil {
			// Not fatal: the loader keeps the previous snapshot and retries on
			// the next TTL expiry.
			log.Warn("caps-override", "load failed, serving detection only", "error", err)
			return nil, err
		}
		return rows, nil
	})
}
