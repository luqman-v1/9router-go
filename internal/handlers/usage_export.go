package handlers

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
)

const exportPageSize = 100

const exportMaxRows = 100_000

// HandleUsageExport streams the request-details ledger as CSV or JSON.
//
// Query parameters, all optional:
//
//	format=csv|json  output shape (default csv)
//	period=<window> same resolver the dashboard uses: today, 24h, 7d, 30d,
//	                 all, or any <n>d / <n>h
//
// The response is an attachment, so a browser saves it rather than rendering
// it. CSV is the default because it opens in a spreadsheet, which is what an
// operator reconciling spend reaches for first.
func HandleUsageExport(repo *db.Repo) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
		if format == "" {
			format = "csv"
		}
		if format != "csv" && format != "json" {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "format must be csv or json")
			return
		}
		since := detailsSince(r.URL.Query().Get("period"), time.Now())
		stamp := time.Now().UTC().Format("2006-01-02")
		if format == "csv" {
			w.Header().Set("Content-Type", "text/csv; charset=utf-8")
			w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="9router-usage-%s.csv"`, stamp))
			writeUsageCSV(w, r, repo, since)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="9router-usage-%s.json"`, stamp))
		writeUsageJSON(w, r, repo, since)
	}
}

func writeUsageCSV(w http.ResponseWriter, r *http.Request, repo *db.Repo, since string) {
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{
		"timestamp", "provider", "model", "connection", "status",
		"ttft_ms", "total_ms", "prompt_tokens", "completion_tokens", "cost_usd",
		"account", "combo", "protocol",
	})
	written, truncated := streamRows(r, repo, since, func(row db.RequestDetailListRow) error {
		return cw.Write([]string{
			row.Timestamp,
			row.Provider,
			row.Model,
			row.ConnectionID,
			row.Status,
			strconv.FormatInt(row.LatencyTTFT, 10),
			strconv.FormatInt(row.LatencyTotal, 10),
			exportTokensField(row.TokensJSON, "prompt_tokens"),
			exportTokensField(row.TokensJSON, "completion_tokens"),
			strconv.FormatFloat(row.Cost, 'f', 6, 64),
			row.Account,
			row.Combo,
			row.Protocol,
		})
	})
	cw.Flush()
	if err := cw.Error(); err != nil {
		return
	}
	if truncated {
		_, _ = fmt.Fprintf(w, "\n# truncated at %d rows; narrow the period for the rest\n", written)
	}
}

func writeUsageJSON(w http.ResponseWriter, r *http.Request, repo *db.Repo, since string) {
	_, _ = w.Write([]byte("["))
	first := true
	_, truncated := streamRows(r, repo, since, func(row db.RequestDetailListRow) error {
		if !first {
			_, _ = w.Write([]byte(","))
		}
		first = false
		obj := map[string]any{
			"timestamp":         row.Timestamp,
			"provider":          row.Provider,
			"model":             row.Model,
			"connection":        row.ConnectionID,
			"status":            row.Status,
			"ttft_ms":           row.LatencyTTFT,
			"total_ms":          row.LatencyTotal,
			"prompt_tokens":     exportTokensField(row.TokensJSON, "prompt_tokens"),
			"completion_tokens": exportTokensField(row.TokensJSON, "completion_tokens"),
			"cost_usd":          row.Cost,
			"account":           row.Account,
			"combo":             row.Combo,
			"protocol":          row.Protocol,
		}
		return json.NewEncoder(w).Encode(obj)
	})
	_, _ = w.Write([]byte("]"))
	_ = truncated
}

func streamRows(r *http.Request, repo *db.Repo, since string, emit func(db.RequestDetailListRow) error) (int, bool) {
	if repo == nil {
		return 0, false
	}
	written := 0
	for {
		if written >= exportMaxRows {
			return written, true
		}
		rows, _, err := repo.GetRequestDetailsPaged(r.Context(), exportPageSize, written, since)
		if err != nil {
			return written, false
		}
		if len(rows) == 0 {
			return written, false
		}
		for _, row := range rows {
			if err := emit(row); err != nil {
				return written, false
			}
			written++
			if written >= exportMaxRows {
				return written, true
			}
		}
	}
}

func exportTokensField(tokensJSON, field string) string {
	if tokensJSON == "" {
		return "0"
	}
	var tokens map[string]any
	if err := json.Unmarshal([]byte(tokensJSON), &tokens); err != nil {
		return "0"
	}
	switch v := tokens[field].(type) {
	case float64:
		return strconv.FormatInt(int64(v), 10)
	case string:
		return v
	default:
		return "0"
	}
}
