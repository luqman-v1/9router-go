package dashboard

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

var backupSectionKeys = map[string][]string{
	"settings":   {"settings", "modelAliases", "customModels", "mitmAlias", "pricing"},
	"providers":  {"providerConnections", "providerNodes"},
	"apiKeys":    {"apiKeys", "modelGroups"},
	"combos":     {"combos"},
	"proxyPools": {"proxyPools"},
}

type backupScope struct {
	Sections  []string `json:"sections,omitempty"`
	Providers []string `json:"providers,omitempty"`
}

var fullImportWipes = []importWipe{
	{stmt: `DELETE FROM settings`},
	{stmt: `DELETE FROM providerConnections`},
	{stmt: `DELETE FROM providerNodes`},
	{stmt: `DELETE FROM proxyPools`},
	{stmt: `DELETE FROM apiKeys`},
	// Without this the access rows outlive their key and accumulate as
	// orphans after every import.
	{stmt: `DELETE FROM api_key_model_access`},
	// Same for the group definitions (#2717): a stale group beside a restored
	// key set is a policy the backup never described.
	{stmt: `DELETE FROM model_access_groups`},
	{stmt: `DELETE FROM combos`},
	{stmt: `DELETE FROM kv WHERE scope IN ('modelAliases', 'customModels', 'mitmAlias', 'pricing')`},
}

type importWipe struct {
	stmt string
	args []any
}

var sectionWipes = map[string][]importWipe{
	"settings": {
		{stmt: `DELETE FROM settings`},
		{stmt: `DELETE FROM kv WHERE scope IN ('modelAliases', 'customModels', 'mitmAlias', 'pricing')`},
	},
	"providers":  {{stmt: `DELETE FROM providerConnections`}, {stmt: `DELETE FROM providerNodes`}},
	"proxyPools": {{stmt: `DELETE FROM proxyPools`}},
	"apiKeys":    {{stmt: `DELETE FROM apiKeys`}, {stmt: `DELETE FROM api_key_model_access`}, {stmt: `DELETE FROM model_access_groups`}},
	"combos":     {{stmt: `DELETE FROM combos`}},
}

var importSectionOrder = []string{"settings", "providers", "proxyPools", "apiKeys", "combos"}

func applyExportScope(out *databaseExport, scope backupScope) {
	sections, providers := scope.Sections, scope.Providers

	if len(sections) > 0 {
		scoped := make(map[string]bool, len(sections))
		for _, s := range sections {
			scoped[s] = true
		}
		if !scoped["settings"] {
			out.Settings = nil
			out.ModelAliases = nil
			out.CustomModels = nil
			out.MitmAlias = nil
			out.Pricing = nil
		}
		if scoped["settings"] && out.Settings == nil {
			out.Settings = map[string]any{}
		}
		if !scoped["providers"] {
			out.ProviderConnections = nil
			out.ProviderNodes = nil
		}
		if !scoped["apiKeys"] {
			out.APIKeys = nil
			out.ModelGroups = nil
		}
		if !scoped["combos"] {
			out.Combos = nil
		}
		if !scoped["proxyPools"] {
			out.ProxyPools = nil
		}
	}

	if len(providers) > 0 {
		want := make(map[string]bool, len(providers))
		for _, p := range providers {
			want[p] = true
		}
		out.ProviderConnections = filterRows(out.ProviderConnections, func(row map[string]any) bool {
			provider, _ := row["provider"].(string)
			return want[provider]
		})
		// A compatible provider's node row shares the connection's provider
		// id, so filtering by id keeps the node with its connections.
		out.ProviderNodes = filterRows(out.ProviderNodes, func(row map[string]any) bool {
			id, _ := row["id"].(string)
			return want[id]
		})
	}

	if len(sections) > 0 {
		out.Scope = &scope
	}
}

func scopeFromQuery(raw string) (backupScope, error) {
	q, err := url.ParseQuery(raw)
	if err != nil || len(q["scope"]) > 1 || len(q["provider"]) > 1 {
		return backupScope{}, errors.New("invalid backup scope query")
	}
	return checkedScope(backupScope{Sections: csvList(q["scope"]), Providers: csvList(q["provider"])})
}

func scopeFromPayload(payload map[string]any) (backupScope, error) {
	value, present := payload["scope"]
	if !present {
		return backupScope{}, nil
	}
	raw, ok := value.(map[string]any)
	if !ok || len(raw) == 0 {
		return backupScope{}, errors.New("invalid backup scope")
	}
	var scope backupScope
	for key, value := range raw {
		items, err := scopeList(value)
		if err != nil {
			return backupScope{}, err
		}
		switch key {
		case "sections":
			scope.Sections = items
		case "providers":
			scope.Providers = items
		default:
			return backupScope{}, errors.New("unknown backup scope field")
		}
	}
	return checkedScope(scope)
}

func checkedScope(scope backupScope) (backupScope, error) {
	for _, provider := range scope.Providers {
		if strings.TrimSpace(provider) == "" {
			return backupScope{}, errors.New("invalid backup provider")
		}
	}
	// Older ?provider= downloads omitted sections and included unrelated
	// tables. Narrow both their restore and new downloads to providers.
	if len(scope.Providers) > 0 && len(scope.Sections) == 0 {
		scope.Sections = []string{"providers"}
	}
	for _, section := range scope.Sections {
		if _, known := backupSectionKeys[section]; !known {
			return backupScope{}, fmt.Errorf("unknown backup section: %s", section)
		}
	}
	return scope, nil
}

func importWipes(scope backupScope) []importWipe {
	if len(scope.Sections) == 0 {
		return fullImportWipes
	}
	scoped := make(map[string]bool, len(scope.Sections))
	for _, s := range scope.Sections {
		scoped[s] = true
	}
	var wipes []importWipe
	for _, section := range importSectionOrder {
		if !scoped[section] {
			continue
		}
		if section == "providers" && len(scope.Providers) > 0 {
			wipes = append(wipes, providerScopedWipes(scope.Providers)...)
			continue
		}
		wipes = append(wipes, sectionWipes[section]...)
	}
	return wipes
}

func providerScopedWipes(providers []string) []importWipe {
	args := make([]any, 0, len(providers))
	for _, p := range providers {
		args = append(args, p)
	}
	in := "(" + strings.TrimSuffix(strings.Repeat("?,", len(args)), ",") + ")"
	return []importWipe{
		{stmt: `DELETE FROM providerConnections WHERE provider IN ` + in, args: args},
		{stmt: `DELETE FROM providerNodes WHERE id IN ` + in, args: args},
	}
}

func payloadKeysInScope(payload map[string]any, scope backupScope) error {
	if len(scope.Sections) == 0 {
		return nil
	}
	owned := make(map[string]bool)
	for _, section := range scope.Sections {
		for _, key := range backupSectionKeys[section] {
			// A backup that predates groups carries no `modelGroups` key: it
			// describes nothing about that table, so absence is tolerated
			// (and the restore leaves the target's groups alone). A key that
			// IS present must still be a valid collection.
			value, present := payload[key]
			if !present && key == "modelGroups" {
				continue
			}
			// Only an explicit empty collection authorizes clearing a table.
			if !validScopedCollection(key, value) {
				return fmt.Errorf("missing or invalid %s in scoped backup", key)
			}
			owned[key] = true
		}
	}
	for key := range payload {
		if !owned[key] {
			delete(payload, key)
		}
	}
	if owned["providerConnections"] && len(scope.Providers) > 0 {
		return validateProviderRows(payload, scope.Providers)
	}
	return nil
}

func validScopedCollection(key string, value any) bool {
	switch key {
	case "settings", "modelAliases", "mitmAlias", "pricing":
		_, ok := value.(map[string]any)
		return ok
	default:
		rows, ok := value.([]any)
		// Every scoped list uses the row ID. A skipped row after the wipe is data loss.
		for _, item := range rows {
			row, _ := item.(map[string]any)
			id, _ := row["id"].(string)
			if strings.TrimSpace(id) == "" {
				return false
			}
		}
		return ok
	}
}

func validateProviderRows(payload map[string]any, providers []string) error {
	allowed := make(map[string]bool, len(providers))
	for _, provider := range providers {
		allowed[provider] = true
	}
	for _, key := range backupSectionKeys["providers"] {
		rows, _ := payload[key].([]any)
		for _, item := range rows {
			row, _ := item.(map[string]any)
			owner, _ := row["id"].(string)
			if key == "providerConnections" {
				owner, _ = row["provider"].(string)
			}
			if !allowed[owner] {
				return fmt.Errorf("invalid or out-of-scope %s row", key)
			}
		}
	}
	return nil
}

func filterRows(rows []map[string]any, keep func(map[string]any) bool) []map[string]any {
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		if keep(row) {
			out = append(out, row)
		}
	}
	return out
}

func csvList(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	items := strings.Split(values[0], ",")
	for i, item := range items {
		items[i] = strings.TrimSpace(item)
	}
	return items
}

func scopeList(v any) ([]string, error) {
	items, ok := v.([]any)
	if !ok || len(items) == 0 {
		return nil, errors.New("expected a nonempty backup scope list")
	}
	out := make([]string, len(items))
	for i, item := range items {
		s, ok := item.(string)
		if !ok {
			return nil, errors.New("invalid backup scope entry")
		}
		out[i] = s
	}
	return out, nil
}
