package app

import (
	"context"
	"strings"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlers/media"
	"9router/proxy/internal/modelhealth"
)

func startModelHealthScheduler(ctx context.Context, repo *db.Repo, chatH *chat.ChatHandler) {
	if repo == nil || chatH == nil {
		return
	}
	// The probe travels the same lane the dashboard's Test button uses, so a
	// second handler is built here rather than reaching into the router's.
	// It is cheap — the constructor only clones a transport — and it keeps
	// this loop independent of the route table it does not own.
	mediaH := media.NewMediaHandler(repo, nil, chatH)
	store := modelhealth.RepoStore{Repo: repo}
	loop := modelhealth.NewLoop(
		store,
		probeFuncFromHandlers(mediaH),
		candidateListerFromRepo(repo),
		func() modelhealth.Config {
			raw, err := repo.GetSettingsRaw()
			if err != nil {
				return modelhealth.Default()
			}
			return modelhealth.ParseConfig(raw["modelHealth"])
		},
	)
	// The dashboard's disabled-models write reports the operator's own
	// enable/disable decisions to this loop, so it needs a handle on it. The
	// router builds the dashboard handler and cannot be threaded the loop
	// through three call sites and every mounting test, so the loop publishes
	// itself here instead.
	modelhealth.PublishLoop(loop)
	go loop.Run(ctx)
}

func probeFuncFromHandlers(mediaH *media.MediaHandler) modelhealth.ProbeFunc {
	return func(ctx context.Context, provider, model string) modelhealth.Verdict {
		res := mediaH.ProbeModelForHealth(ctx, provider+"/"+model)
		return modelhealth.Verdict{
			OK:      res.OK,
			Error:   res.Error,
			Blocked: res.Blocked,
			ResetAt: res.ResetAt,
		}
	}
}

func candidateListerFromRepo(repo *db.Repo) func() []modelhealth.Candidate {
	return func() []modelhealth.Candidate {
		customs, err := repo.GetCustomModels()
		if err != nil {
			return nil
		}
		out := make([]modelhealth.Candidate, 0, len(customs))
		for _, cm := range customs {
			if cm == nil || cm.ID == "" || cm.ProviderAlias == "" {
				continue
			}
			if !isLLMCustomType(cm.Type) {
				continue
			}
			out = append(out, modelhealth.Candidate{Provider: cm.ProviderAlias, Model: cm.ID})
		}
		return out
	}
}

func isLLMCustomType(modelType string) bool {
	switch strings.TrimSpace(modelType) {
	case "", "llm", "chat", "completion":
		return true
	}
	return false
}
