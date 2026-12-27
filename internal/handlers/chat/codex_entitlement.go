package chat

import (
	"context"
	json "encoding/json/v2"
	"net/http"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/thinking"
)

// isCodexEntitlementRefusal reports a 400 saying this ChatGPT account's plan
// does not include the model. Another account may still serve it. The whole
// message must match: upstream errors can echo client input, and a substring
// match would let one client lock the model on accounts others share.
func isCodexEntitlementRefusal(provider, model string, ue *upstreamError) bool {
	if provider != "codex" || ue == nil || ue.Local || ue.StatusCode != http.StatusBadRequest {
		return false
	}
	var body struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(ue.Body, &body); err != nil {
		return false
	}
	base, _ := thinking.ParseSuffix(model)
	return body.Error.Code == "model_not_found" &&
		body.Error.Message == "The '"+base+"' model is not supported when using Codex with a ChatGPT account."
}

// parkUnentitledCodexAccount locks only this model on only this account, so
// rotation moves on and later requests skip it. The lock is short because the
// refusal costs no quota and a plan can change.
func (h *ChatHandler) parkUnentitledCodexAccount(ctx context.Context, provider, model, connID string, ue *upstreamError) bool {
	if !isCodexEntitlementRefusal(provider, model, ue) {
		return false
	}
	if !handlerutil.IsProbeContext(ctx) {
		if err := h.Repo.LockConnectionModel(ctx, connID, model, providers.ModelCooldownSec, 0); err != nil {
			log.Warn("fallback", "model lock failed", "conn", connID, "provider", provider, "model", model, "error", err)
		}
	}
	log.Info("fallback", "account plan lacks model, trying next account", "conn", connID, "provider", provider, "model", model)
	return true
}
