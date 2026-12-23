package dashboard

import (
	"9router/proxy/internal/db"
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

type jailbreakSyncRepoStore struct {
	repo *db.Repo
}

func (s *jailbreakSyncRepoStore) ListSources(ctx context.Context) ([]JailbreakSyncSource, error) {
	raw, err := s.repo.GetKVContext(ctx, jailbreakSyncScope, jailbreakSyncSourceKey)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(raw) == "" {
		// First read: seed the default so a fresh install has a library.
		srcs := defaultJailbreakSyncSources()
		if err := s.SaveSources(ctx, srcs); err != nil {
			return nil, err
		}
		return srcs, nil
	}
	var srcs []JailbreakSyncSource
	if err := json.Unmarshal([]byte(raw), &srcs); err != nil {
		return nil, fmt.Errorf("decode sync sources: %w", err)
	}
	return srcs, nil
}

func (s *jailbreakSyncRepoStore) SaveSources(ctx context.Context, sources []JailbreakSyncSource) error {
	raw, err := json.Marshal(sources)
	if err != nil {
		return fmt.Errorf("encode sync sources: %w", err)
	}
	return s.repo.SetKVContext(ctx, jailbreakSyncScope, jailbreakSyncSourceKey, string(raw))
}

func (s *jailbreakSyncRepoStore) Presets(ctx context.Context) ([]*db.JailbreakDoc, error) {
	return s.repo.ListJailbreakPresetsContext(ctx)
}

func (s *jailbreakSyncRepoStore) SavePreset(ctx context.Context, preset *db.JailbreakDoc) error {
	return s.repo.SaveJailbreakPresetContext(ctx, preset)
}

func (s *jailbreakSyncRepoStore) FetchFiles(ctx context.Context, src JailbreakSyncSource) ([]githubFile, []jailbreakImportRefusal, string, error) {
	parsed, err := parseJailbreakImportTarget(src.Target)
	if err != nil {
		return nil, nil, "", err
	}
	if parsed.Github == nil {
		return nil, nil, "", errJailbreakBadTarget
	}
	gh := *parsed.Github
	if src.Ref != "" {
		gh.Ref = src.Ref
	}
	files, skipped, ref, err := defaultJailbreakImporter.collectFiles(ctx, gh)
	return files, skipped, ref, err
}

func (s *jailbreakSyncRepoStore) FetchText(ctx context.Context, src JailbreakSyncSource, ref, filePath string) (string, error) {
	parsed, err := parseJailbreakImportTarget(src.Target)
	if err != nil {
		return "", err
	}
	gh := *parsed.Github
	if ref == "" {
		ref = src.Ref
	}
	if ref != "" {
		gh.Ref = ref
	}
	text, err := defaultJailbreakImporter.fetchText(ctx, defaultJailbreakImporter.rawURL(gh, ref, filePath), maxJailbreakImportFileBytes)
	if err != nil {
		// A pinned ref that a raw mirror refuses is retried unqualified, because
		// that is how several proxies serve the same file: they resolve the ref
		// themselves and reject a branch name in the path.
		text, err = defaultJailbreakImporter.fetchText(ctx, defaultJailbreakImporter.rawURL(gh, "HEAD", filePath), maxJailbreakImportFileBytes)
	}
	return text, err
}
