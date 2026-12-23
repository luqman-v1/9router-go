package media

import (
	"strings"

	"9router/proxy/internal/db"
)

const cliPlaceholderKey = "sk_9router"

func strAny(v any) string {
	s, _ := v.(string)
	return s
}

// resolveCLIKey ports resolveCliApiKey (decolua/9router
// src/app/api/cli-tools/resolveApiKey.js, 06eda8b08): the caller's key, then
// the previously stored one, then the first active dashboard key, then "".
// A deployment without requireApiKey works with no key at all, and the
// placeholder is never written. The resolved key is returned for the config
// write only — never logged and never echoed in a response.
func resolveCLIKey(repo *db.Repo, caller, stored any) string {
	if key := strings.TrimSpace(strAny(caller)); key != "" && key != cliPlaceholderKey {
		return key
	}
	if key := strings.TrimSpace(strAny(stored)); key != "" && key != cliPlaceholderKey {
		return key
	}
	if repo == nil {
		return ""
	}
	keys, err := repo.GetApiKeys()
	if err != nil {
		return ""
	}
	for _, k := range keys {
		if k.IsActive == 1 {
			if key := strings.TrimSpace(k.Key); key != "" {
				return key
			}
		}
	}
	return ""
}
