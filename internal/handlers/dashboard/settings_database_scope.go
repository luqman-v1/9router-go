package dashboard

import (
	"errors"
	"fmt"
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
	"apiKeys":    {"apiKeys", "modelGroups"},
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
	// Same for the group definitions (#2717): a stale group beside a restored
	// key set is a policy the backup never described.
	{stmt: `DELETE FROM model_access_groups`},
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
	"apiKeys":    {{stmt: `DELETE FROM apiKeys`}, {stmt: `DELETE FROM api_key_model_access`}, {stmt: `DELETE FROM model_access_groups`}},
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

// A malformed query must not silently become an unrestricted download.
func scopeFromQuery(raw string) (backupScope, error) {
	q, err := url.ParseQuery(raw)
	if err != nil || len(q["scope"]) > 1 || len(q["provider"]) > 1 {
		return backupScope{}, errors.New("invalid backup scope query")
	}
	return checkedScope(backupScope{Sections: csvList(q["scope"]), Providers: csvList(q["provider"])})
}

// Only an absent scope denotes a legacy full backup. Never discard a bad
// selector: doing so broadens the set of rows the restore deletes.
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

// Deletes and inserts must agree on provider ownership: connections belong
// to their provider column, nodes to their own ID.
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
