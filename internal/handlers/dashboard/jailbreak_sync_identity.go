package dashboard

import (
	"9router/proxy/internal/db"
	"strings"
)

// jailbreakSyncOrigin is the value stored on a preset written by a pass of this
// source, so a later pass recognises its own work. The ref is part of it: a
// source pinned to a tag owns different presets from the same repository
// following main, and the two must not overwrite each other.
func jailbreakSyncOrigin(src JailbreakSyncSource, ref string) string {
	return strings.TrimSpace(src.Target) + "@" + ref
}

// jailbreakSyncPresetID derives a preset id from the repository and the file,
// in the "username_github-model-vX" convention the operator asked for:
// togg53192-cmd/jailbreaks → "togg53192-cmd_jailbreaks", and
// "DeepSeek/deepseek v4.md" → "deepseek-v4", so the full id is
// "togg53192-cmd_jailbreaks-deepseek-v4".
//
// A file that already follows the convention keeps its own name: a repository
// whose files are already "username_github-model-vN.md" must not end up with the
// owner twice, which would make the id unreadable and the preset unrecognisable
// in a binding dropdown.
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

// jailbreakSyncRepoSlug turns "owner/repo" (or a full GitHub URL) into the
// "owner_repo" token used in a preset id, so the separator is stable whatever
// form the operator typed the target in.
//
// The separator is deliberate: the operator's convention joins the owner and the
// repository with an underscore ("username_github-model-vX"), which keeps a name
// that already carries hyphens — "giienew-9router-pro" — readable, and it means a
// hyphen inside a repository name can never be mistaken for the boundary between
// the repository and the model. A URL whose host carries no owner/repo pair has
// no repository to name, so its host is slugified whole.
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

// jailbreakSyncPresetName is what the library list shows. The file's own name
// reads better than an id, and the repository is what tells two collections
// apart when both carry a deepseek file.
func jailbreakSyncPresetName(src JailbreakSyncSource, filePath string) string {
	return jailbreakFileStem(filePath)
}

// mergeSyncKeywords unions the keywords already stored with the ones the file
// name derives, so an operator's hand-added rule survives an update.
//
// The store's normalisation is the union, which is what a preset the operator
// extended needs: dropping their rule would silently un-arm a model they bound
// on the next pass. A keyword whose text was derived from the old file name is
// not distinguishable from one they added, so the safe direction is to keep
// both; an operator who wants a stale rule gone deletes it on the preset.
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
