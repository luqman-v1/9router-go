package chat

import (
	"bytes"
	"context"
	"net/http"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
)

// isCodexEntitlementRefusal reports a 400 saying this ChatGPT account's plan
// does not include the model. Another account may still serve it.
func isCodexEntitlementRefusal(provider string, ue *upstreamError) bool {
	return provider == "codex" && ue != nil && !ue.Local && ue.StatusCode == http.StatusBadRequest &&
		bytes.Contains(bytes.ToLower(ue.Body), []byte("not supported when using codex with a chatgpt account"))
}

// parkUnentitledCodexAccount locks only this model on only this account, so
// rotation moves on and later requests skip it. The lock is short because the
// refusal costs no quota and a plan can change.
func (h *ChatHandler) parkUnentitledCodexAccount(ctx context.Context, provider, model, connID string, ue *upstreamError) bool {
	if !isCodexEntitlementRefusal(provider, ue) {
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
