package dashboard

import (
	"9router/proxy/internal/db"
	"strings"
)

func jailbreakSyncOrigin(src JailbreakSyncSource, ref string) string {
	return strings.TrimSpace(src.Target) + "@" + ref
}

func jailbreakSyncPresetID(src JailbreakSyncSource, filePath string) string {
	repo := jailbreakSyncRepoSlug(src.Target)
	stem := slugify(jailbreakFileStem(filePath))
	// The stem already opens with the repository's own token, in either spelling
	// of the join a file may use, so prefixing again would double it. Without
	// this, a collection whose files already follow the convention produces ids
	// like "me_repo-me_repo-model-v1".
	stemNorm := strings.ReplaceAll(stem, "_", "-")
	repoNorm := strings.ReplaceAll(repo, "_", "-")
	if strings.HasPrefix(stemNorm, repoNorm+"-") {
		return stem
	}
	return repo + "-" + stem
}

func jailbreakSyncRepoSlug(target string) string {
	t := strings.TrimSpace(target)
	if i := strings.Index(t, "://"); i >= 0 {
		t = t[i+3:]
		if i := strings.Index(t, "/"); i >= 0 {
			t = t[i+1:]
		}
	}
	t = strings.TrimSuffix(t, ".git")
	// "owner/repo" is the GitHub shorthand; anything deeper is a path inside one,
	// and only the first two segments name the repository.
	if segs := strings.Split(t, "/"); len(segs) >= 2 && segs[0] != "" && segs[1] != "" {
		return slugify(segs[0]) + "_" + slugify(strings.TrimSuffix(segs[1], ".git"))
	}
	return slugify(strings.ReplaceAll(t, "/", "-"))
}

func jailbreakSyncPresetName(src JailbreakSyncSource, filePath string) string {
	return jailbreakFileStem(filePath)
}

func mergeSyncKeywords(existing, derived []db.JailbreakKeyword) []db.JailbreakKeyword {
	if len(existing) == 0 {
		return derived
	}
	out := make([]db.JailbreakKeyword, 0, len(existing)+len(derived))
	out = append(out, existing...)
	seen := make(map[string]bool, len(existing))
	for _, kw := range existing {
		seen[strings.ToLower(strings.TrimSpace(kw.Text))] = true
	}
	for _, kw := range derived {
		low := strings.ToLower(strings.TrimSpace(kw.Text))
		if seen[low] {
			continue
		}
		seen[low] = true
		out = append(out, kw)
	}
	return out
}
