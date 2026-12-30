package modelhealth

import (
	json "encoding/json/v2"
	"strings"

	"9router/proxy/internal/db"
)

// RepoStore adapts the dashboard repository to the loop's Store interface.
//
// It exists so the loop package does not import the db package: the loop is
// the part worth testing without a database, and the KV scope names stay in
// one place rather than being spelled at every call site.
type RepoStore struct {
	Repo *db.Repo
}

func (s RepoStore) GetKV(scope, key string) (string, error) {
	all, err := s.Repo.GetKVScope(scope)
	if err != nil {
		return "", err
	}
	return all[key], nil
}

func (s RepoStore) SetKV(scope, key, value string) error {
	return s.Repo.SetKV(scope, key, value)
}

func (s RepoStore) DisabledModels(provider string) ([]string, error) {
	raw, err := s.GetKV("disabledModels", provider)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var ids []string
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		return nil, nil
	}
	return ids, nil
}

func (s RepoStore) SaveDisabledModels(provider string, ids []string) error {
	encoded, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	return s.Repo.SetKV("disabledModels", provider, string(encoded))
}
