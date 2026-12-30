package dashboard

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/proxy"
)

const displayCurrencySettingKey = "displayCurrency"

const maxCurrencyRates = 24

const currencyRateTimeout = 8 * time.Second

var currencyCodePattern = regexp.MustCompile(`^[A-Z]{3}$`)

var currencyRateSources = []string{
	"https://open.er-api.com/v6/latest/USD",
	"https://api.frankfurter.app/latest?from=USD",
}

func normalizeDisplayCurrency(value any) map[string]any {
	container, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	code, hasCode := normalizeCurrencyCode(container["code"])
	rates := normalizeCurrencyRates(container["rates"])
	if !hasCode && len(rates) == 0 {
		return nil
	}
	if !hasCode {
		code = "USD"
	}
	// A row that predates the feature carries no flag; a single amount in the
	// chosen currency is what it showed, so that is what it keeps.
	showBoth := false
	if raw, present := container["showBoth"]; present {
		showBoth, _ = raw.(bool)
	}
	out := map[string]any{
		"code":     code,
		"rates":    rates,
		"showBoth": showBoth,
	}
	if stamp, ok := normalizeCurrencyTimestamp(container["updatedAt"]); ok {
		out["updatedAt"] = stamp
	}
	return out
}

func normalizeCurrencyCode(raw any) (string, bool) {
	text, ok := raw.(string)
	if !ok {
		return "", false
	}
	code := strings.ToUpper(strings.TrimSpace(text))
	if !currencyCodePattern.MatchString(code) {
		return "", false
	}
	return code, true
}

func normalizeCurrencyRates(value any) map[string]any {
	raw, ok := value.(map[string]any)
	if !ok {
		return map[string]any{}
	}
	valid := make(map[string]any, len(raw))
	for key, candidate := range raw {
		code, ok := normalizeCurrencyCode(key)
		if !ok {
			continue
		}
		rate, ok := currencyRate(candidate)
		if !ok {
			continue
		}
		if _, seen := valid[code]; seen {
			continue
		}
		valid[code] = rate
	}
	// The cap is applied after sorting, so which codes survive does not depend
	// on Go's randomized map order.
	codes := make([]string, 0, len(valid))
	for code := range valid {
		codes = append(codes, code)
	}
	sort.Strings(codes)
	if len(codes) > maxCurrencyRates {
		codes = codes[:maxCurrencyRates]
	}
	out := make(map[string]any, len(codes))
	for _, code := range codes {
		out[code] = valid[code]
	}
	return out
}

func currencyRate(value any) (float64, bool) {
	var rate float64
	switch typed := value.(type) {
	case float64:
		rate = typed
	case int:
		rate = float64(typed)
	case int64:
		rate = float64(typed)
	default:
		return 0, false
	}
	if math.IsNaN(rate) || math.IsInf(rate, 0) || rate <= 0 || rate > 1e9 {
		return 0, false
	}
	return rate, true
}

func normalizeCurrencyTimestamp(value any) (string, bool) {
	text, ok := value.(string)
	if !ok {
		return "", false
	}
	if _, err := time.Parse(time.RFC3339, text); err != nil {
		return "", false
	}
	return text, true
}

func applyDisplayCurrencyUpdate(updates map[string]any) {
	raw, present := updates[displayCurrencySettingKey]
	if !present {
		return
	}
	if normalized := normalizeDisplayCurrency(raw); normalized != nil {
		updates[displayCurrencySettingKey] = normalized
		return
	}
	updates[displayCurrencySettingKey] = nil
}

func sanitizeDisplayCurrency(settings map[string]any) {
	raw, present := settings[displayCurrencySettingKey]
	if !present {
		return
	}
	if normalized := normalizeDisplayCurrency(raw); normalized != nil {
		settings[displayCurrencySettingKey] = normalized
		return
	}
	delete(settings, displayCurrencySettingKey)
}

func storedDisplayCurrency(repo *db.Repo) (map[string]any, error) {
	raw, err := repo.GetSettingsRaw()
	if err != nil {
		return nil, fmt.Errorf("read stored display currency: %w", err)
	}
	return normalizeDisplayCurrency(raw[displayCurrencySettingKey]), nil
}

func mergeRefreshedRates(repo *db.Repo, fetched map[string]any, codes []string) (map[string]any, []string) {
	stored, err := storedDisplayCurrency(repo)
	if err != nil {
		return nil, nil
	}
	// Stored rates win priority in the cap: a table already at maxCurrencyRates
	// keeps every stored code rather than letting a fetched overflow evict the
	// alphabetically-last one (VND, a manual rate). Fetched rates still
	// overwrite codes both tables carry, but a brand-new code from the provider
	// is admitted only while the union is below the cap.
	storedRates := normalizeCurrencyRates(stored["rates"])
	merged := make(map[string]any, len(storedRates)+len(fetched))
	for code, rate := range storedRates {
		merged[code] = rate
	}

	overlaid := make([]string, 0, len(fetched))
	for code := range fetched {
		overlaid = append(overlaid, code)
	}
	sort.Strings(overlaid)
	for _, code := range overlaid {
		normalized, ok := normalizeCurrencyCode(code)
		if !ok {
			continue
		}
		rate, ok := currencyRate(fetched[code])
		if !ok {
			continue
		}
		if _, stored := merged[normalized]; !stored && len(merged) >= maxCurrencyRates {
			continue
		}
		merged[normalized] = rate
	}
	return normalizeCurrencyRates(merged), missingRequestedRates(fetched, codes)
}

func missingRequestedRates(fetched map[string]any, codes []string) []string {
	missing := make([]string, 0, len(codes))
	for _, code := range codes {
		if _, covered := fetched[code]; !covered {
			missing = append(missing, code)
		}
	}
	return missing
}

func refreshShowBoth(repo *db.Repo, payload *bool) (bool, error) {
	if payload != nil {
		return *payload, nil
	}
	stored, err := storedDisplayCurrency(repo)
	if err != nil {
		return false, err
	}
	showBoth, _ := stored["showBoth"].(bool)
	return showBoth, nil
}

func countStoredRates(fetched, merged map[string]any) int {
	stored := 0
	for code := range fetched {
		if _, ok := merged[code]; ok {
			stored++
		}
	}
	return stored
}

type currencyRefreshRequest struct {
	Code     string   `json:"code"`
	ShowBoth *bool    `json:"showBoth"`
	Codes    []string `json:"codes"`
}

func (h *DashboardHandler) HandleRefreshCurrencyRates(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writePlainError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer func() { _ = r.Body.Close() }()

	var payload currencyRefreshRequest
	if err := json.Unmarshal(body, &payload); err != nil {
		writePlainError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	code, ok := normalizeCurrencyCode(payload.Code)
	if !ok {
		writePlainError(w, http.StatusBadRequest, "code must be a three-letter currency code")
		return
	}
	codes := normalizeRequestedCodes(payload.Codes)
	if len(codes) == 0 {
		writePlainError(w, http.StatusBadRequest, "codes must list at least one three-letter currency code")
		return
	}

	rates, source, err := fetchCurrencyRates(r.Context(), codes)
	if err != nil {
		writePlainError(w, http.StatusBadGateway, err.Error())
		return
	}

	showBoth, err := refreshShowBoth(h.Repo, payload.ShowBoth)
	if err != nil {
		writePlainError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// The overlay keeps every rate the operator already stored and lets the
	// provider's answer overwrite the ones it published, so a refresh never
	// deletes a manual rate for a code this provider does not carry. A nil table
	// means the stored row could not be read: fail rather than write a table
	// that is missing whatever was there.
	merged, missing := mergeRefreshedRates(h.Repo, rates, codes)
	if merged == nil {
		writePlainError(w, http.StatusInternalServerError, "failed to read the stored rates")
		return
	}
	stored := map[string]any{
		"code":      code,
		"rates":     merged,
		"showBoth":  showBoth,
		"updatedAt": time.Now().UTC().Format(time.RFC3339),
	}
	if err := h.Repo.UpdateSettingsRaw(map[string]any{displayCurrencySettingKey: stored}); err != nil {
		writePlainError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// ratesStored counts the rates from the provider this refresh actually
	// stored; the table is larger, because it also keeps every manual rate the
	// provider did not publish. ratesMissing names the requested codes the
	// provider did not publish, whose manual rates survived.
	response := map[string]any{
		"source":       source,
		"ratesStored":  countStoredRates(rates, merged),
		"ratesMissing": missing,
	}
	if raw, err := h.Repo.GetSettingsRaw(); err == nil {
		sanitizeDisplayCurrency(raw)
		response["displayCurrency"] = raw[displayCurrencySettingKey]
		handlerutil.WriteJSON(w, http.StatusOK, response)
		return
	}
	response["displayCurrency"] = stored
	handlerutil.WriteJSON(w, http.StatusOK, response)
}

func normalizeRequestedCodes(raw []string) []string {
	codes := make([]string, 0, len(raw))
	for _, candidate := range raw {
		code, ok := normalizeCurrencyCode(candidate)
		if !ok {
			continue
		}
		if len(codes) == maxCurrencyRates {
			break
		}
		duplicate := false
		for _, seen := range codes {
			if seen == code {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		codes = append(codes, code)
	}
	return codes
}

func fetchCurrencyRates(ctx context.Context, codes []string) (map[string]any, string, error) {
	client := &http.Client{Transport: proxy.NewSafeTransport(), Timeout: currencyRateTimeout}
	wanted := make(map[string]struct{}, len(codes))
	for _, code := range codes {
		wanted[code] = struct{}{}
	}

	var attempts []string
	for _, source := range currencyRateSources {
		rates, err := readCurrencyRates(ctx, client, source, wanted)
		if err != nil {
			attempts = append(attempts, fmt.Sprintf("%s: %v", source, err))
			continue
		}
		if len(rates) == 0 {
			attempts = append(attempts, source+": no requested currency in the response")
			continue
		}
		return rates, source, nil
	}
	return nil, "", fmt.Errorf("no rate provider answered (%s)", strings.Join(attempts, "; "))
}

func readCurrencyRates(ctx context.Context, client *http.Client, source string, wanted map[string]struct{}) (map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "9Router")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status %d", resp.StatusCode)
	}

	// A rate payload is small; the cap keeps a broken or hostile provider from
	// streaming an unbounded body into memory. encoding/json/v2 decodes bytes,
	// so the reader is drained rather than handed straight to Unmarshal.
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var payload struct {
		Rates map[string]any `json:"rates"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}

	rates := make(map[string]any, len(wanted))
	for code, value := range payload.Rates {
		normalized, ok := normalizeCurrencyCode(code)
		if !ok {
			continue
		}
		if _, wantedCode := wanted[normalized]; !wantedCode {
			continue
		}
		if rate, ok := currencyRate(value); ok {
			rates[normalized] = rate
		}
	}
	return rates, nil
}
