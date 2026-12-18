package dashboard

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"9router/proxy/internal/handlerutil"
)

// HandleExportDatabase handles GET /api/settings/database (backup download).
//
// A dashboard session authorizes this on its own, the same way every other
// dashboard read does. Demanding the re-typed password header as well meant the
// download only worked for a caller able to set a custom header, so a plain
// browser link — or any instance reached through a reverse proxy that strips
// it — was refused with 401 and the export looked permanently blocked (issue #47).
// The password header stays as the step-up path for a script that already has it.
//
// The payload is shipped as pretty-printed JSON with a download filename, the
// way upstream answers the profile page's export button, so a saved backup is
// readable without unzipping it (issue #160). Import still accepts both the JSON
// download and the older .zip archives.
func (h *DashboardHandler) HandleExportDatabase(w http.ResponseWriter, r *http.Request) {
	if !h.exportAuthorized(r) {
		writePlainError(w, http.StatusUnauthorized, "Invalid password")
		return
	}

	scope, err := scopeFromQuery(r.URL.RawQuery)
	if err != nil {
		writePlainError(w, http.StatusBadRequest, err.Error())
		return
	}
	payload, err := h.exportDatabase(r.Context())
	if err != nil {
		writePlainError(w, http.StatusInternalServerError, "Failed to export database")
		return
	}
	applyExportScope(payload, scope)

	nowStr := time.Now().Format("2006-01-02")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="9router-backup-%s.json"`, nowStr))
	handlerutil.WriteJSONIndented(w, http.StatusOK, payload)
}

// HandleImportDatabase handles POST /api/settings/database (backup restore).
func (h *DashboardHandler) HandleImportDatabase(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer func() { _ = r.Body.Close() }()

	var payload map[string]any

	// Support zip archives (PK\x03\x04 header)
	if len(body) >= 4 && body[0] == 'P' && body[1] == 'K' && body[2] == 3 && body[3] == 4 {
		zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
		if err != nil {
			writePlainError(w, http.StatusBadRequest, "Invalid zip archive")
			return
		}
		var jsonBytes []byte
		for _, f := range zr.File {
			if strings.HasSuffix(strings.ToLower(f.Name), ".json") {
				rc, err := f.Open()
				if err != nil {
					continue
				}
				jsonBytes, _ = io.ReadAll(io.LimitReader(rc, 64<<20))
				_ = rc.Close()
				break
			}
		}
		if len(jsonBytes) == 0 {
			writePlainError(w, http.StatusBadRequest, "No json file found inside zip archive")
			return
		}
		if err := json.Unmarshal(jsonBytes, &payload); err != nil || payload == nil {
			writePlainError(w, http.StatusBadRequest, "Invalid database payload inside zip")
			return
		}
	} else {
		if err := json.Unmarshal(body, &payload); err != nil || payload == nil {
			writePlainError(w, http.StatusBadRequest, "Invalid database payload")
			return
		}
	}

	password, _ := payload["password"].(string)
	delete(payload, "password")

	if !trustedRequest(r) && !h.verifyDashboardPassword(password) &&
		!h.verifyDashboardPassword(r.Header.Get(passwordHeader)) {
		writePlainError(w, http.StatusUnauthorized, "Invalid password")
		return
	}

	scope, err := scopeFromPayload(payload)
	if err != nil {
		writePlainError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := payloadKeysInScope(payload, scope); err != nil {
		writePlainError(w, http.StatusBadRequest, err.Error())
		return
	}
	dryRun := isDryRun(r)
	report, err := h.importDatabase(r.Context(), payload, scope, dryRun)
	if errors.Is(err, errSafetySnapshot) {
		writePlainError(w, http.StatusInternalServerError, "Failed to write safety snapshot")
		return
	}
	if err != nil {
		writePlainError(w, http.StatusBadRequest, err.Error())
		return
	}

	// upstream re-applies the outbound proxy env here; the Go runtime has no
	// equivalent yet (no outboundProxyUrl handling), so nothing to re-apply.

	if dryRun {
		report["success"] = true
		report["dryRun"] = true
		handlerutil.WriteJSON(w, http.StatusOK, report)
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"success": true})
}

// databaseExport is the backup payload shape shared with the Next dashboard so
// a backup taken on one runtime restores on the other.
type databaseExport struct {
	Settings            map[string]any   `json:"settings,omitzero"`
	ProviderConnections []map[string]any `json:"providerConnections"`
	ProviderNodes       []map[string]any `json:"providerNodes"`
	ProxyPools          []map[string]any `json:"proxyPools"`
	APIKeys             []map[string]any `json:"apiKeys"`
	Combos              []map[string]any `json:"combos"`
	ModelAliases        map[string]any   `json:"modelAliases"`
	CustomModels        []any            `json:"customModels"`
	MitmAlias           map[string]any   `json:"mitmAlias"`
	Pricing             map[string]any   `json:"pricing"`
	// Model access groups (#2717): a key's allowlist can reference a group by
	// name, so a backup that dropped the definitions would restore keys whose
	// references resolve to nothing — fail-closed, but a silent policy loss.
	ModelGroups []map[string]any `json:"modelGroups"`
	// Scope is set when the download was scoped by section or provider. It
	// is what tells the restore to leave the unscoped tables alone.
	Scope *backupScope `json:"scope,omitempty"`
}

// queryer is the read surface shared by *sql.DB and *sql.Tx, so the export
// walk can run either directly or inside one snapshot transaction.
type queryer interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

// exportDatabase reads the dashboard tables into the shared backup payload.
//
// Every read happens inside one transaction. Reading table by table on a bare
// *sql.DB would let a write land between two queries, so a key deleted between
// the apiKeys query and the access query would export as a key with no
// allowlist — which restores as unrestricted. The transaction pins one
// snapshot for the whole walk, so the backup is a state the database was
// actually in.
func (h *DashboardHandler) exportDatabase(ctx context.Context) (*databaseExport, error) {
	rawDB := h.Repo.RawDB()
	tx, err := rawDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck // read-only; nothing to salvage

	out := &databaseExport{
		ProviderConnections: []map[string]any{},
		ProviderNodes:       []map[string]any{},
		ProxyPools:          []map[string]any{},
		APIKeys:             []map[string]any{},
		Combos:              []map[string]any{},
		ModelGroups:         []map[string]any{},
		ModelAliases:        map[string]any{},
		CustomModels:        []any{},
		MitmAlias:           map[string]any{},
		Pricing:             map[string]any{},
	}

	settings, err := getSettingsRawTx(ctx, tx)
	if err != nil {
		return nil, err
	}
	if sanitized := stripSecretSettings(settings); len(sanitized) > 0 {
		out.Settings = sanitized
	}

	if out.ProviderConnections, err = selectRows(tx,
		`SELECT id, provider, authType, name, email, priority, isActive, data, createdAt, updatedAt FROM providerConnections`); err != nil {
		return nil, err
	}
	for _, row := range out.ProviderConnections {
		mergeDataColumn(row, "id", "provider", "authType", "name", "email", "priority", "isActive", "createdAt", "updatedAt")
		normalizeBool(row, "isActive")
	}

	if out.ProviderNodes, err = selectRows(tx,
		`SELECT id, type, name, data, createdAt, updatedAt,
		        rpmLimit, tpmLimit, concurrencyLimit, tokenQuota, queueTimeoutMs, quotaResetId,
		        COALESCE(contractExpiresAt, '') AS contractExpiresAt,
		        COALESCE(costLimitMicros, 0) AS costLimitMicros, COALESCE(costPeriod, '') AS costPeriod,
		        COALESCE(costAlertPct, 0) AS costAlertPct, COALESCE(costHardCutoff, 0) AS costHardCutoff
		   FROM providerNodes`); err != nil {
		return nil, err
	}
	for _, row := range out.ProviderNodes {
		// The limit columns are real columns, so mergeDataColumn needs them named
		// as well: it rebuilds each row from the data blob overlaid with the listed
		// columns, and a column named in neither place would drop out of the backup
		// while the restore still looked successful.
		mergeDataColumn(row, "id", "type", "name", "createdAt", "updatedAt",
			"rpmLimit", "tpmLimit", "concurrencyLimit", "tokenQuota", "queueTimeoutMs",
			"quotaResetId", "contractExpiresAt",
			"costLimitMicros", "costPeriod", "costAlertPct", "costHardCutoff")
	}

	if out.ProxyPools, err = selectRows(tx,
		`SELECT id, isActive, testStatus, data, createdAt, updatedAt FROM proxyPools`); err != nil {
		return nil, err
	}
	for _, row := range out.ProxyPools {
		mergeDataColumn(row, "id", "isActive", "testStatus", "createdAt", "updatedAt")
		normalizeBool(row, "isActive")
	}

	// The note rides with the row: it is editable metadata the operator keeps
	// alongside the name (#2626), and a backup that dropped it would silently
	// strip the annotation on restore.
	if out.APIKeys, err = selectRows(tx,
		`SELECT id, key, name, note, machineId, isActive, createdAt,
		        rateLimitRPM, rateLimitTPM, rateLimitConcurrency, tokenQuota, queueTimeoutMs,
		        limitMicros, limitTokens, budgetPeriod, alertPct, hardCutoff
		   FROM apiKeys`); err != nil {
		return nil, err
	}
	// The per-key model allowlist is a separate table, so selecting apiKeys
	// alone drops it. A restored key would then silently allow every model
	// again — the one outcome a restriction exists to prevent.
	access, err := selectRows(tx,
		`SELECT api_key_id, model FROM api_key_model_access ORDER BY api_key_id, model`)
	if err != nil {
		return nil, err
	}
	allowlists := make(map[string][]string)
	for _, row := range access {
		keyID, _ := row["api_key_id"].(string)
		model, _ := row["model"].(string)
		if keyID != "" && model != "" {
			allowlists[keyID] = append(allowlists[keyID], model)
		}
	}
	for _, row := range out.APIKeys {
		normalizeBool(row, "isActive")
		models := []string{}
		if id, _ := row["id"].(string); id != "" && len(allowlists[id]) > 0 {
			models = allowlists[id]
		}
		// Both shapes are always emitted. `allowedModels` is what a Go instance
		// reads back; `access` is what the Node dashboard reads. Emitting only
		// one of them means a backup taken here restores unrestricted there.
		row["allowedModels"] = models
		row["access"] = accessShape(models)
	}

	// The group definitions ride with the keys section: a restore that kept
	// `group:beta` references while dropping the beta row would fail every
	// such key closed.
	if out.ModelGroups, err = selectRows(tx,
		`SELECT name, models, created_at, updated_at FROM model_access_groups ORDER BY name`); err != nil {
		return nil, err
	}

	if out.Combos, err = selectRows(tx,
		`SELECT id, name, kind, models, matchRules, createdAt, updatedAt FROM combos`); err != nil {
		return nil, err
	}
	for _, row := range out.Combos {
		row["models"] = parseJSONValue(row["models"], []any{})
	}

	if err := loadKVScopes(tx, out); err != nil {
		return nil, err
	}
	// Nothing was written, so the commit only releases the snapshot. It is
	// still required: the deferred Rollback would undo nothing but would end
	// the transaction all the same.
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

// getSettingsRawTx reads the settings blob inside an existing transaction, so
// the export's settings and its table walks come from the same snapshot.
func getSettingsRawTx(ctx context.Context, tx *sql.Tx) (map[string]any, error) {
	var rawData string
	err := tx.QueryRowContext(ctx, `SELECT data FROM settings WHERE id = 1`).Scan(&rawData)
	if errors.Is(err, sql.ErrNoRows) {
		return map[string]any{}, nil
	}
	if err != nil {
		return nil, err
	}
	if rawData == "" {
		return map[string]any{}, nil
	}
	raw := map[string]any{}
	if err := json.Unmarshal([]byte(rawData), &raw); err != nil || raw == nil {
		return map[string]any{}, nil
	}
	return raw, nil
}

var errSafetySnapshot = errors.New("write safety snapshot")

// importDatabase wipes the dashboard tables and restores a backup payload,
// matching Next's importDb transaction. A scoped payload (scope from the
// backup file) wipes and restores only its sections; an unscoped one keeps
// the full wipe every section of the database expects.
//
// A dry run walks the identical transaction and rolls it back, so the report
// describes what a real import would do without writing anything. Rolling back
// is what makes that true: every statement runs, so a payload that would fail
// halfway fails here too instead of looking clean.
func (h *DashboardHandler) importDatabase(ctx context.Context, payload map[string]any, scope backupScope, dryRun bool) (map[string]any, error) {
	if !dryRun {
		// Keep concurrent restores from snapshotting the same pre-import state.
		snapshotMu.Lock()
		defer snapshotMu.Unlock()
		// Every import first takes a safety snapshot: the restore wipes the
		// dashboard tables, so a payload that turns out wrong must leave the
		// pre-import state recoverable (9router-pro pro.3/pro.5). Refusing
		// beats importing without one — an unwritable snapshots directory
		// means an unwritable backup strategy.
		if _, err := h.writeSnapshotLocked(ctx, snapshotPrefixSafety, safetySnapshotKeep); err != nil {
			return nil, fmt.Errorf("%w: %w", errSafetySnapshot, err)
		}
	}
	rawDB := h.Repo.RawDB()
	tx, err := rawDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	// Secrets are stripped from the backup, so a restore must not let their
	// absence delete the live credentials: wiping the settings row without
	// them would silently reset the dashboard to the default password and
	// disable OIDC. Read them inside the transaction before the wipe.
	liveSecrets, err := readSettingsSecrets(tx)
	if err != nil {
		return nil, err
	}

	// A scoped apiKeys backup that predates groups carries no `modelGroups`
	// key: it describes nothing about that table, so the restore leaves the
	// target's groups exactly as it found them instead of wiping them. A
	// payload that carries the key (even empty) declares the groups state and
	// gets the wipe.
	wipes := importWipes(scope)
	if _, hasGroups := payload["modelGroups"]; !hasGroups {
		wipes = slices.DeleteFunc(wipes, func(w importWipe) bool {
			return strings.Contains(w.stmt, "model_access_groups")
		})
	}
	for _, wipe := range wipes {
		if _, err := tx.ExecContext(ctx, wipe.stmt, wipe.args...); err != nil {
			return nil, err
		}
	}

	if settings, ok := payload["settings"].(map[string]any); ok && (len(settings) > 0 || len(scope.Sections) > 0) {
		restored := make(map[string]any, len(settings)+len(liveSecrets))
		for k, v := range settings {
			restored[k] = v
		}
		// A backup that predates the export sanitiser — or one taken from a
		// different runtime — still wins; only a missing key falls back to
		// the live value. An empty value means "no password here", not
		// "reset this machine to the default", so it falls back too.
		for k, v := range liveSecrets {
			if s, provided := restored[k].(string); !provided || s == "" {
				restored[k] = v
			}
		}
		b, err := json.Marshal(restored)
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO settings(id, data) VALUES(1, ?) ON CONFLICT(id) DO UPDATE SET data = excluded.data`, string(b),
		); err != nil {
			return nil, err
		}
	}

	// After the scoped delete, a conflicting ID may belong to a different
	// provider. A plain insert rejects it and rolls the entire restore back.
	insertConnection := `INSERT INTO providerConnections(id, provider, authType, name, email, priority, isActive, data, createdAt, updatedAt)
		 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	if len(scope.Providers) == 0 {
		insertConnection += ` ON CONFLICT(id) DO UPDATE SET
			 provider=excluded.provider, authType=excluded.authType, name=excluded.name, email=excluded.email,
			 priority=excluded.priority, isActive=excluded.isActive, data=excluded.data,
			 createdAt=excluded.createdAt, updatedAt=excluded.updatedAt`
	}
	connections, _ := payload["providerConnections"].([]any)
	for _, item := range connections {
		c, ok := item.(map[string]any)
		if !ok {
			continue
		}
		data := restData(c, "id", "provider", "authType", "name", "email", "priority", "isActive", "createdAt", "updatedAt")
		if _, err := tx.ExecContext(ctx, insertConnection,
			c["id"], c["provider"], stringDefault(c["authType"], "oauth"), stringDefault(c["name"], nil),
			stringDefault(c["email"], nil), c["priority"], boolValue(c["isActive"]), data,
			stringDefault(c["createdAt"], nowISO()), stringDefault(c["updatedAt"], nowISO()),
		); err != nil {
			return nil, err
		}
	}

	nodes, _ := payload["providerNodes"].([]any)
	for _, item := range nodes {
		n, ok := item.(map[string]any)
		if !ok {
			continue
		}
		// A restored node must come back with the limits it had: a backup that
		// silently lifted a node's ceiling would turn disaster recovery into an
		// accidental opening of the throttle, the same reason apiKeys carries its
		// own limits below. quotaResetId travels too — it is the mark the lifetime
		// quota is measured from, and restoring the spend without the mark would
		// charge the node for tokens it had already been forgiven.
		data := restData(n, "id", "type", "name", "createdAt", "updatedAt",
			"rpmLimit", "tpmLimit", "concurrencyLimit", "tokenQuota", "queueTimeoutMs",
			"quotaResetId", "contractExpiresAt",
			"costLimitMicros", "costPeriod", "costAlertPct", "costHardCutoff")
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO providerNodes(id, type, name, data, createdAt, updatedAt,
			        rpmLimit, tpmLimit, concurrencyLimit, tokenQuota, queueTimeoutMs, quotaResetId,
			        contractExpiresAt, costLimitMicros, costPeriod, costAlertPct, costHardCutoff)
			 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(id) DO UPDATE SET type=excluded.type, name=excluded.name, data=excluded.data,
			 createdAt=excluded.createdAt, updatedAt=excluded.updatedAt,
			 rpmLimit=excluded.rpmLimit, tpmLimit=excluded.tpmLimit,
			 concurrencyLimit=excluded.concurrencyLimit, tokenQuota=excluded.tokenQuota,
			 queueTimeoutMs=excluded.queueTimeoutMs, quotaResetId=excluded.quotaResetId,
			 contractExpiresAt=excluded.contractExpiresAt,
			 costLimitMicros=excluded.costLimitMicros, costPeriod=excluded.costPeriod,
			 costAlertPct=excluded.costAlertPct, costHardCutoff=excluded.costHardCutoff`,
			n["id"], stringDefault(n["type"], nil), stringDefault(n["name"], nil), data,
			stringDefault(n["createdAt"], nowISO()), stringDefault(n["updatedAt"], nowISO()),
			intDefault(n["rpmLimit"], 0), intDefault(n["tpmLimit"], 0),
			intDefault(n["concurrencyLimit"], 0), intDefault(n["tokenQuota"], 0),
			intDefault(n["queueTimeoutMs"], 0), intDefault(n["quotaResetId"], 0),
			stringDefault(n["contractExpiresAt"], ""),
			int64(intDefault(n["costLimitMicros"], 0)), stringDefault(n["costPeriod"], ""),
			intDefault(n["costAlertPct"], 0), boolToInt(n["costHardCutoff"]),
		); err != nil {
			return nil, err
		}
	}

	pools, _ := payload["proxyPools"].([]any)
	for _, item := range pools {
		p, ok := item.(map[string]any)
		if !ok {
			continue
		}
		data := restData(p, "id", "isActive", "testStatus", "createdAt", "updatedAt")
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO proxyPools(id, isActive, testStatus, data, createdAt, updatedAt) VALUES(?, ?, ?, ?, ?, ?)
			 ON CONFLICT(id) DO UPDATE SET isActive=excluded.isActive, testStatus=excluded.testStatus,
			 data=excluded.data, createdAt=excluded.createdAt, updatedAt=excluded.updatedAt`,
			p["id"], boolValue(p["isActive"]), stringDefault(p["testStatus"], "unknown"), data,
			stringDefault(p["createdAt"], nowISO()), stringDefault(p["updatedAt"], nowISO()),
		); err != nil {
			return nil, err
		}
	}

	keys, _ := payload["apiKeys"].([]any)
	for _, item := range keys {
		k, ok := item.(map[string]any)
		if !ok {
			continue
		}
		keyID, _ := k["id"].(string)
		if keyID == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO apiKeys(id, key, name, note, machineId, isActive, createdAt,
			        rateLimitRPM, rateLimitTPM, rateLimitConcurrency, tokenQuota, queueTimeoutMs,
			        limitMicros, limitTokens, budgetPeriod, alertPct, hardCutoff)
			 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(id) DO UPDATE SET
			 key=excluded.key, name=excluded.name, note=excluded.note, machineId=excluded.machineId, isActive=excluded.isActive,
			 createdAt=excluded.createdAt, rateLimitRPM=excluded.rateLimitRPM, rateLimitTPM=excluded.rateLimitTPM,
			 rateLimitConcurrency=excluded.rateLimitConcurrency, tokenQuota=excluded.tokenQuota,
			 queueTimeoutMs=excluded.queueTimeoutMs, limitMicros=excluded.limitMicros,
			 limitTokens=excluded.limitTokens, budgetPeriod=excluded.budgetPeriod,
			 alertPct=excluded.alertPct, hardCutoff=excluded.hardCutoff`,
			k["id"], k["key"], stringDefault(k["name"], nil), stringDefault(k["note"], nil), stringDefault(k["machineId"], nil),
			boolValue(k["isActive"]), stringDefault(k["createdAt"], nowISO()),
			// A restored key must come back with the limits it had: a backup
			// that silently lifted every rate limit and token quota would turn
			// disaster recovery into an accidental opening of the throttle.
			// Missing columns coerce to 0 (unlimited), which is the same
			// meaning an absent column has on the live row.
			intDefault(k["rateLimitRPM"], 0), intDefault(k["rateLimitTPM"], 0),
			intDefault(k["rateLimitConcurrency"], 0), intDefault(k["tokenQuota"], 0),
			intDefault(k["queueTimeoutMs"], 0),
			// The per-period budget travels for the same reason: a restore that
			// dropped it would leave the key spending against a ceiling the
			// dashboard still shows as set.
			intDefault(k["limitMicros"], 0), intDefault(k["limitTokens"], 0),
			stringDefault(k["budgetPeriod"], ""), intDefault(k["alertPct"], 0),
			boolToInt(k["hardCutoff"]),
		); err != nil {
			return nil, err
		}
		for _, model := range importAllowlist(k) {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO api_key_model_access(api_key_id, model, created_at) VALUES(?, ?, ?)
				 ON CONFLICT(api_key_id, model) DO UPDATE SET created_at=excluded.created_at`,
				keyID, model, stringDefault(k["createdAt"], nowISO()),
			); err != nil {
				return nil, err
			}
		}
	}

	// Group definitions restore beside the keys that reference them; a
	// payload that predates groups simply carries no rows, and the wipe above
	// then correctly leaves the target with none.
	groups, _ := payload["modelGroups"].([]any)
	for _, item := range groups {
		g, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name, _ := g["name"].(string)
		if name == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO model_access_groups(name, models, created_at, updated_at) VALUES(?, ?, ?, ?)
			 ON CONFLICT(name) DO UPDATE SET models=excluded.models, updated_at=excluded.updated_at`,
			name, stringDefault(g["models"], ""), stringDefault(g["createdAt"], nowISO()), stringDefault(g["updatedAt"], nowISO()),
		); err != nil {
			return nil, err
		}
	}

	combos, _ := payload["combos"].([]any)
	for _, item := range combos {
		c, ok := item.(map[string]any)
		if !ok {
			continue
		}
		models, err := json.Marshal(c["models"])
		if err != nil {
			models = []byte("[]")
		}
		rules, err := json.Marshal(c["matchRules"])
		if err != nil || string(rules) == "null" {
			rules = []byte("[]")
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO combos(id, name, kind, models, matchRules, createdAt, updatedAt) VALUES(?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(id) DO UPDATE SET name=excluded.name, kind=excluded.kind, models=excluded.models,
			 matchRules=excluded.matchRules, createdAt=excluded.createdAt, updatedAt=excluded.updatedAt`,
			c["id"], c["name"], stringDefault(c["kind"], nil), string(models), string(rules),
			stringDefault(c["createdAt"], nowISO()), stringDefault(c["updatedAt"], nowISO()),
		); err != nil {
			return nil, err
		}
	}

	if err := writeKVPayload(ctx, tx, "modelAliases", payload["modelAliases"], true); err != nil {
		return nil, err
	}
	if err := writeKVPayload(ctx, tx, "customModels", payload["customModels"], false); err != nil {
		return nil, err
	}
	if err := writeKVPayload(ctx, tx, "mitmAlias", payload["mitmAlias"], true); err != nil {
		return nil, err
	}
	if err := writeKVPayload(ctx, tx, "pricing", payload["pricing"], true); err != nil {
		return nil, err
	}

	report := importReport(payload)
	report["warnings"] = headerLimitWarnings(payload)
	if dryRun {
		// Roll back rather than commit: the deferred Rollback above is what
		// undoes every statement, so the report describes real work that was
		// then discarded instead of a separate estimate that could disagree
		// with what the import would actually do.
		return report, nil
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	h.Repo.InvalidateCustomModelExtraBody()
	return report, nil
}
