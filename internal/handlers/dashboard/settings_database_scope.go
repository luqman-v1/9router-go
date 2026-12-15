package dashboard

import (
	"net/url"
	"strings"
)

// Scoped backup/restore (9router-pro pro.5): a download can be scoped by
// section and by provider, and a scoped file restores only what it carries,
// leaving the rest of the database as it found it. Section names are the
// payload keys they own, so the filter and the restore stay keyed to one map.

// backupSectionKeys maps one backup section to the payload keys it owns. The
// kv catalog scopes ride with settings: they are the non-secret settings
// surface of a backup, and splitting them into a section of their own would
// make a settings-scoped restore half-restore.
var backupSectionKeys = map[string][]string{
	"settings":   {"settings", "modelAliases", "customModels", "mitmAlias", "pricing"},
	"providers":  {"providerConnections", "providerNodes"},
	"apiKeys":    {"apiKeys"},
	"combos":     {"combos"},
	"proxyPools": {"proxyPools"},
}

// backupScope is the scope block a scoped export writes into the payload so
// the restore knows what it is holding.
type backupScope struct {
	Sections  []string `json:"sections,omitempty"`
	Providers []string `json:"providers,omitempty"`
}

// fullImportWipes is the complete wipe a full backup import runs. Order is
// dependency-safe and unchanged from before scoping existed.
var fullImportWipes = []importWipe{
	{stmt: `DELETE FROM settings`},
	{stmt: `DELETE FROM providerConnections`},
	{stmt: `DELETE FROM providerNodes`},
	{stmt: `DELETE FROM proxyPools`},
	{stmt: `DELETE FROM apiKeys`},
	// Without this the access rows outlive their key and accumulate as
	// orphans after every import.
	{stmt: `DELETE FROM api_key_model_access`},
	{stmt: `DELETE FROM combos`},
	{stmt: `DELETE FROM kv WHERE scope IN ('modelAliases', 'customModels', 'mitmAlias', 'pricing')`},
}

// importWipe is one DELETE an import runs, with the args the scope adds.
type importWipe struct {
	stmt string
	args []any
}

// sectionWipes maps one backup section to the wipe statements it owns, in
// fullImportWipes order, for a section scoped without a provider list.
var sectionWipes = map[string][]importWipe{
	"settings": {
		{stmt: `DELETE FROM settings`},
		{stmt: `DELETE FROM kv WHERE scope IN ('modelAliases', 'customModels', 'mitmAlias', 'pricing')`},
	},
	"providers":  {{stmt: `DELETE FROM providerConnections`}, {stmt: `DELETE FROM providerNodes`}},
	"proxyPools": {{stmt: `DELETE FROM proxyPools`}},
	"apiKeys":    {{stmt: `DELETE FROM apiKeys`}, {stmt: `DELETE FROM api_key_model_access`}},
	"combos":     {{stmt: `DELETE FROM combos`}},
}

// importSectionOrder walks the sections in fullImportWipes order, so a scoped
// wipe runs the same sequence a full one would.
var importSectionOrder = []string{"settings", "providers", "proxyPools", "apiKeys", "combos"}

// applyExportScope filters the payload to the requested sections and
// providers and records the scope in the payload. Sections not named, and
// connections of providers not named, are dropped from the backup rather
// than from the import: a scoped download must not carry data its restore
// would then have to ignore.
func applyExportScope(out *databaseExport, q url.Values) {
	sections := csvList(q.Get("scope"))
	providers := csvList(q.Get("provider"))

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
		if !scoped["providers"] {
			out.ProviderConnections = nil
			out.ProviderNodes = nil
		}
		if !scoped["apiKeys"] {
			out.APIKeys = nil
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

	if len(sections) > 0 || len(providers) > 0 {
		out.Scope = &backupScope{Sections: sections, Providers: providers}
	}
}

// scopeFromPayload reads the scope block a scoped export wrote. A payload
// with no block is a full backup and imports the way it always has.
func scopeFromPayload(payload map[string]any) backupScope {
	raw, ok := payload["scope"].(map[string]any)
	if !ok {
		return backupScope{}
	}
	var scope backupScope
	for _, s := range toStringList(raw["sections"]) {
		if _, known := backupSectionKeys[s]; known {
			scope.Sections = append(scope.Sections, s)
		}
	}
	scope.Providers = toStringList(raw["providers"])
	return scope
}

// importWipes lists the DELETE statements one import runs. A scoped payload
// wipes only the tables its sections own, so a scoped restore leaves the
// rest of the database as it found it; an unscoped one keeps the full wipe.
// A provider-scoped providers section deletes only the named providers'
// rows: restoring one provider's backup must not delete its siblings.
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

// providerScopedWipes deletes exactly the named providers' rows. The match
// is the raw column the export filtered on: a connection's provider spelling
// and its node row's id, so the restore replaces the rows the scoped backup
// carried and nothing else.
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

// payloadKeysInScope drops every payload key the scope does not own, so a
// hand-edited file that claims one scope while carrying another section's
// rows cannot write tables the scoped restore deliberately left alone.
func payloadKeysInScope(payload map[string]any, scope backupScope) {
	if len(scope.Sections) == 0 {
		return
	}
	owned := make(map[string]bool)
	for _, section := range scope.Sections {
		for _, key := range backupSectionKeys[section] {
			owned[key] = true
		}
	}
	for key := range payload {
		if !owned[key] {
			delete(payload, key)
		}
	}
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

func csvList(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if v := strings.TrimSpace(part); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func toStringList(v any) []string {
	items, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if s, ok := item.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}
