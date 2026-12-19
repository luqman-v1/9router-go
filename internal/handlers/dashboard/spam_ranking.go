package dashboard

import (
	"net/http"
	"strconv"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
)

// GET /api/spam-ranking?period=24h|7d|30d|all&limit=N — the abuse view's read
// side (issue #2661, behaviour from 9router-pro v0.5.109-pro.29). The payload
// names client IPs and masked keys; masked keys only, a full key never
// reaches this response because the capture table never stores one.

// spamValidPeriods is the selectable window set; anything else reads as the
// default, the same forgiving parse Pro's route uses.
var spamValidPeriods = map[string]bool{"24h": true, "7d": true, "30d": true, "all": true}

const (
	spamDefaultPeriod = "7d"
	spamDefaultLimit  = 50
	spamMaxLimit      = 200
)

// spamRankingResponse is the wire shape: {byIp, byKey, totals} from the
// windowed aggregation, the newest per-request rows, and the blocklist —
// one request, three reads, the same promise.all Pro's route runs.
type spamRankingResponse struct {
	Period  string              `json:"period"`
	ByIP    []spamIPRowJSON     `json:"byIp"`
	ByKey   []spamKeyRowJSON    `json:"byKey"`
	Totals  db.SpamTotals       `json:"totals"`
	Recent  []spamRecentRowJSON `json:"recent"`
	Blocked []db.BlockedIPEntry `json:"blocked"`
}

type spamIPRowJSON struct {
	Rank       int      `json:"rank"`
	IP         string   `json:"ip"`
	Country    string   `json:"country"`
	Flag       string   `json:"flag"`
	Requests   int64    `json:"requests"`
	Errors     int64    `json:"errors"`
	Rate429    int64    `json:"rate429"`
	UniqueKeys int64    `json:"uniqueKeys"`
	Keys       []string `json:"keys"`
	FirstSeen  string   `json:"firstSeen"`
	LastSeen   string   `json:"lastSeen"`
}

type spamKeyRowJSON struct {
	Rank      int    `json:"rank"`
	APIKey    string `json:"apiKeyMasked"`
	Requests  int64  `json:"requests"`
	Errors    int64  `json:"errors"`
	Rate429   int64  `json:"rate429"`
	UniqueIPs int64  `json:"uniqueIps"`
	FirstSeen string `json:"firstSeen"`
	LastSeen  string `json:"lastSeen"`
}

type spamRecentRowJSON struct {
	Ts         string `json:"timestamp"`
	ClientIP   string `json:"clientIp"`
	Country    string `json:"country"`
	Flag       string `json:"flag"`
	APIKey     string `json:"apiKeyMasked"`
	Status     string `json:"status"`
	StatusCode int    `json:"statusCode"`
}

// HandleGetSpamRanking handles GET /api/spam-ranking.
func (h *DashboardHandler) HandleGetSpamRanking(w http.ResponseWriter, r *http.Request) {
	period := r.URL.Query().Get("period")
	if !spamValidPeriods[period] {
		period = spamDefaultPeriod
	}
	limit := spamDefaultLimit
	if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n > 0 {
		limit = n
	}
	if limit > spamMaxLimit {
		limit = spamMaxLimit
	}
	since := db.SpamPeriodWindow(period, time.Now())

	ranking, err := h.Repo.GetSpamRanking(r.Context(), since, limit)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	recent, err := h.Repo.GetRecentSpamLog(r.Context(), spamDefaultLimit)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	blocked, err := h.Repo.ListBlockedIPs()
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if blocked == nil {
		blocked = []db.BlockedIPEntry{}
	}

	resp := spamRankingResponse{
		Period:  period,
		ByIP:    []spamIPRowJSON{},
		ByKey:   []spamKeyRowJSON{},
		Totals:  ranking.Totals,
		Recent:  []spamRecentRowJSON{},
		Blocked: blocked,
	}
	for i, row := range ranking.ByIP {
		resp.ByIP = append(resp.ByIP, spamIPRowJSON{
			Rank:       i + 1,
			IP:         row.IP,
			Country:    spamCountryOrUnknown(row.Country),
			Flag:       countryFlag(row.Country),
			Requests:   row.Requests,
			Errors:     row.Errors,
			Rate429:    row.Rate429,
			UniqueKeys: row.UniqueKeys,
			Keys:       row.Keys,
			FirstSeen:  spamTimestamp(row.FirstSeen),
			LastSeen:   spamTimestamp(row.LastSeen),
		})
	}
	for i, row := range ranking.ByKey {
		resp.ByKey = append(resp.ByKey, spamKeyRowJSON{
			Rank:      i + 1,
			APIKey:    spamKeyOrPlaceholder(row.MaskedKey),
			Requests:  row.Requests,
			Errors:    row.Errors,
			Rate429:   row.Rate429,
			UniqueIPs: row.UniqueIPs,
			FirstSeen: spamTimestamp(row.FirstSeen),
			LastSeen:  spamTimestamp(row.LastSeen),
		})
	}
	for _, row := range recent {
		resp.Recent = append(resp.Recent, spamRecentRowJSON{
			Ts:         spamTimestamp(row.Ts),
			ClientIP:   row.ClientIP,
			Country:    spamCountryOrUnknown(row.Country),
			Flag:       countryFlag(row.Country),
			APIKey:     spamKeyOrPlaceholder(row.MaskedKey),
			Status:     row.Status,
			StatusCode: row.StatusCode,
		})
	}

	// no-store, like Pro's route: the payload is IP-attributed operator data,
	// not something a shared cache should hold.
	w.Header().Set("Cache-Control", "no-store")
	handlerutil.WriteJSON(w, http.StatusOK, resp)
}

// countryFlag renders the regional-indicator emoji for an ISO country code.
// Unknown, empty or malformed codes render as "" and the UI falls back to a
// globe — no external image dependency, works offline, Pro's behaviour.
func countryFlag(code string) string {
	if len(code) != 2 {
		return ""
	}
	c := code
	if c[0] < 'A' || c[0] > 'Z' || c[1] < 'A' || c[1] > 'Z' {
		return ""
	}
	base := rune(0x1F1E6)
	return string(base+rune(c[0]-'A')) + string(base+rune(c[1]-'A'))
}

func spamCountryOrUnknown(c string) string {
	if c == "" {
		return "unknown"
	}
	return c
}

// spamKeyOrPlaceholder keeps Pro's bucket name for rows with no client key.
func spamKeyOrPlaceholder(k string) string {
	if k == "" {
		return "local-no-key"
	}
	return k
}

// spamTimestamp renders a unix-micros stamp as the RFC3339 the dashboard's
// formatters already read. 0 reads as empty rather than 1970.
func spamTimestamp(micros int64) string {
	if micros <= 0 {
		return ""
	}
	return time.UnixMicro(micros).UTC().Format(time.RFC3339)
}
