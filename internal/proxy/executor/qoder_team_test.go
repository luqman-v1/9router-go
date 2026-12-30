package executor

import (
	"testing"

	"9router/proxy/internal/providers"
)

// Qoder Teams is a third deployment beside qoder and qoder-cn: its own
// transport, its own alias, and the CN region for its endpoint table. A
// provider the dashboard offers but the executor does not register is offered
// and then fails to route.
func TestQoderTeamProviderTransport(t *testing.T) {
	const id = "qoder-team"
	cfg, ok := providers.KnownProviders[id]
	if !ok {
		t.Fatalf("KnownProviders has no entry for %q", id)
	}
	const wantBase = "https://gateway.qoder.com.cn/algo/api/v2/service/pro/sse/agent_chat_generation"
	if cfg.BaseURL != wantBase {
		t.Errorf("BaseURL = %q, want %q", cfg.BaseURL, wantBase)
	}
	if got := providers.ResolveAlias("qdteam"); got != id {
		t.Errorf("ResolveAlias(qdteam) = %q, want %q", got, id)
	}
	if got := providers.RegistryAliases[id]; got != "qdteam" {
		t.Errorf("RegistryAliases[%q] = %q, want qdteam", id, got)
	}
	if Get(id) == nil {
		t.Fatalf("no executor registered for %q", id)
	}
}

// The three Qoder deployments must never alias onto one another, and Teams
// resolves to the CN region so its model list and userinfo come from the CN
// hosts.
func TestQoderTeamIsolatedFromSiblings(t *testing.T) {
	intl := providers.KnownProviders["qoder"].BaseURL
	cn := providers.KnownProviders["qoder-cn"].BaseURL
	team := providers.KnownProviders["qoder-team"].BaseURL
	if team != cn {
		t.Errorf("qoder-team base %q != qoder-cn base %q", team, cn)
	}
	if team == intl {
		t.Error("qoder-team shares the intl gateway")
	}
	if providers.ResolveAlias("qd") != "qoder" || providers.ResolveAlias("qdcn") != "qoder-cn" {
		t.Error("sibling aliases must stay pinned to their own provider")
	}
	if QoderRegionOf("qoder-team") != QoderRegionCN {
		t.Error("qoder-team must resolve to the CN region")
	}
	ep := QoderEndpointsFor("qoder-team")
	if ep.UserInfoURL != "https://openapi.qoder.com.cn/api/v1/userinfo" {
		t.Errorf("userinfo = %q", ep.UserInfoURL)
	}
	if ep.ModelListURL != "https://gateway.qoder.com.cn/algo/api/v2/model/list" {
		t.Errorf("model list = %q", ep.ModelListURL)
	}
	if ep.ModelListURLAlt != "" {
		t.Errorf("CN has no api2 split, got alt %q", ep.ModelListURLAlt)
	}
}

// A `qdteam/<model>` wire id must reduce to the bare model key, the same as
// `qd/` and `qdcn/`.
func TestQoderModelKeyAcceptsTeamPrefix(t *testing.T) {
	if got := qoderModelKey("qdteam/qfmodel"); got != "qfmodel" {
		t.Errorf("qoderModelKey(qdteam/qfmodel) = %q", got)
	}
}

// Capability parity (AGENTS.md section 3.E): Teams serves the same catalog as
// qoder-cn, so every catalog model must resolve the same window, output cap and
// capability set on both.
func TestQoderTeamCapabilitiesMatchQoderCN(t *testing.T) {
	teamModels := providers.ProviderModels["qoder-team"]
	if len(teamModels) != 18 {
		t.Fatalf("qoder-team catalog = %d models, want 18", len(teamModels))
	}
	for _, model := range teamModels {
		team := providers.GetCapabilitiesDetailForModel("qoder-team", model)
		cn := providers.GetCapabilitiesDetailForModel("qoder-cn", model)
		if team.ContextWindow != cn.ContextWindow || team.MaxOutput != cn.MaxOutput {
			t.Errorf("%s: team (%d/%d) != cn (%d/%d)", model,
				team.ContextWindow, team.MaxOutput, cn.ContextWindow, cn.MaxOutput)
		}
		if team.Vision != cn.Vision || team.Reasoning != cn.Reasoning || team.Tools != cn.Tools ||
			team.ThinkingFormat != cn.ThinkingFormat || team.ThinkingCanDisable != cn.ThinkingCanDisable {
			t.Errorf("%s: team capabilities %+v != cn %+v", model, team, cn)
		}
		if team.ContextWindow <= 128000 && team.ContextWindow != 0 {
			t.Errorf("%s resolved to the floor %d", model, team.ContextWindow)
		}
	}
}
