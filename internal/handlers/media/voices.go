package media

import (
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"9router/proxy/internal/handlerutil"
)

// Voice listing for the media-providers dashboard. Mirrors the Next.js
// /api/media-providers/tts/voices route: ?provider= edge-tts (default) |
// local-device | elevenlabs | gemini, ?lang=<code> filter, ?apiKey for elevenlabs.

const (
	elevenVoicesURL   = "https://api.elevenlabs.io/v1/voices"
	deepgramModelsURL = "https://api.deepgram.com/v1/models"
	inworldVoicesURL  = "https://api.inworld.ai/tts/v1/voices"
	minimaxVoiceURL   = "https://api.minimax.io/v1/get_voice"
	minimaxCNVoiceURL = "https://api.minimaxi.com/v1/get_voice"
	edgeUA            = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/146.0.0.0 Safari/537.36"
	voicesCacheTTL    = 24 * time.Hour
)

// edgeVoicesURL is a var so tests can stub the upstream.
var edgeVoicesURL = "https://speech.platform.bing.com/consumer/speech/synthesize/readaloud/voices/list?trustedclienttoken=6A5AA1D4EAFF4E9FB37E23D68491D6F4"

type voiceCacheEntry struct {
	voices []map[string]any
	time   time.Time
}

var (
	voiceCacheMu       sync.Mutex
	edgeVoiceCache     voiceCacheEntry
	elevenVoiceCache   = map[string]voiceCacheEntry{} // by API key
	minimaxVoiceCache  = map[string]voiceCacheEntry{} // by apiKey+provider+voiceType
	deepgramVoiceCache voiceCacheEntry
	inworldVoiceCache  voiceCacheEntry
	localVoiceCache    voiceCacheEntry
)

// ponytail: hardcoded subset of Intl.DisplayNames("en"); unknown codes fall
// back to the raw code (the JS catch path). Add codes as needed.
var countryNames = map[string]string{
	"US": "United States", "GB": "United Kingdom", "AU": "Australia", "CA": "Canada",
	"IN": "India", "IE": "Ireland", "NZ": "New Zealand", "PH": "Philippines",
	"SG": "Singapore", "ZA": "South Africa", "FR": "France", "CH": "Switzerland",
	"BE": "Belgium", "DE": "Germany", "AT": "Austria", "ES": "Spain",
	"MX": "Mexico", "AR": "Argentina", "CO": "Colombia", "CL": "Chile",
	"PE": "Peru", "VE": "Venezuela", "IT": "Italy", "PT": "Portugal",
	"BR": "Brazil", "JP": "Japan", "KR": "South Korea", "CN": "China",
	"TW": "Taiwan", "HK": "Hong Kong", "MO": "Macao", "RU": "Russia",
	"NL": "Netherlands", "SE": "Sweden", "NO": "Norway", "DK": "Denmark",
	"FI": "Finland", "PL": "Poland", "TR": "Turkey", "VN": "Vietnam",
	"TH": "Thailand", "ID": "Indonesia", "MY": "Malaysia", "AE": "United Arab Emirates",
	"EG": "Egypt", "IL": "Israel", "GR": "Greece", "CZ": "Czechia",
	"HU": "Hungary", "RO": "Romania", "UA": "Ukraine", "HR": "Croatia",
	"SK": "Slovakia", "SI": "Slovenia", "BG": "Bulgaria", "RS": "Serbia",
	"LT": "Lithuania", "LV": "Latvia", "EE": "Estonia", "IS": "Iceland",
	"KE": "Kenya", "NG": "Nigeria", "TZ": "Tanzania", "PK": "Pakistan",
	"BD": "Bangladesh", "LK": "Sri Lanka", "NP": "Nepal", "KH": "Cambodia",
	"SA": "Saudi Arabia", "QA": "Qatar", "KW": "Kuwait", "CY": "Cyprus",
	"MT": "Malta", "LU": "Luxembourg", "BN": "Brunei", "BY": "Belarus",
	"GE": "Georgia", "AM": "Armenia", "AZ": "Azerbaijan", "KZ": "Kazakhstan",
	"UZ": "Uzbekistan", "MM": "Myanmar", "LA": "Laos",
	"ZW": "Zimbabwe", "GH": "Ghana",
	"CM": "Cameroon", "CI": "Ivory Coast", "SN": "Senegal", "MA": "Morocco",
	"DZ": "Algeria", "TN": "Tunisia", "JO": "Jordan", "LB": "Lebanon",
	"BH": "Bahrain", "OM": "Oman", "YE": "Yemen", "IR": "Iran",
	"AF": "Afghanistan",
}

var langNames = map[string]string{
	"en": "English", "fr": "French", "de": "German", "es": "Spanish",
	"it": "Italian", "pt": "Portuguese", "ja": "Japanese", "ko": "Korean",
	"zh": "Chinese", "ru": "Russian", "ar": "Arabic", "nl": "Dutch",
	"pl": "Polish", "tr": "Turkish", "vi": "Vietnamese", "th": "Thai",
	"id": "Indonesian", "ms": "Malay", "hi": "Hindi", "sv": "Swedish",
	"no": "Norwegian", "da": "Danish", "fi": "Finnish", "cs": "Czech",
	"el": "Greek", "he": "Hebrew", "hu": "Hungarian", "ro": "Romanian",
	"sk": "Slovak", "uk": "Ukrainian", "bg": "Bulgarian", "hr": "Croatian",
	"ca": "Catalan", "sr": "Serbian", "sl": "Slovenian", "lt": "Lithuanian",
	"lv": "Latvian", "et": "Estonian", "is": "Icelandic", "fa": "Persian",
	"ur": "Urdu", "bn": "Bengali", "ta": "Tamil", "te": "Telugu",
	"mr": "Marathi", "gu": "Gujarati", "kn": "Kannada", "ml": "Malayalam",
	"pa": "Punjabi", "si": "Sinhala", "ne": "Nepali", "km": "Khmer",
	"my": "Burmese", "mn": "Mongolian", "am": "Amharic", "sw": "Swahili",
	"af": "Afrikaans", "cy": "Welsh", "ga": "Irish", "mt": "Maltese",
	"sq": "Albanian", "az": "Azerbaijani", "kk": "Kazakh", "uz": "Uzbek",
	"bs": "Bosnian", "mk": "Macedonian", "tl": "Filipino", "zu": "Zulu",
	"yo": "Yoruba", "ig": "Igbo", "ha": "Hausa", "so": "Somali",
}

func countryName(code, fallback string) string {
	c := code
	if c == "" {
		c = fallback
	}
	if c != "" {
		if n, ok := countryNames[c]; ok {
			return n
		}
	}
	return c
}

func langName(code string) string {
	if n, ok := langNames[code]; ok {
		return n
	}
	return code
}

// HandleAudioVoices lists available audio voices per provider.
func (h *MediaHandler) HandleAudioVoices(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	provider := q.Get("provider")
	if provider == "" {
		provider = "edge-tts"
	}
	langFilter := q.Get("lang")

	var (
		voices []map[string]any
		err    error
	)
	switch provider {
	case "edge-tts":
		voices, err = fetchEdgeTTSVoices(h.Client, r.Context())
	case "deepgram":
		voices, err = h.fetchDeepgramVoices(r.Context())
	case "inworld":
		voices, err = h.fetchInworldVoices(r.Context())
	case "minimax", "minimax-cn":
		voices, err = h.fetchMinimaxVoices(r.Context(), provider, q.Get("voice_type"))
	case "elevenlabs":
		apiKey := q.Get("apiKey")
		if apiKey == "" && h.Repo != nil {
			if conns, cerr := h.Repo.GetProviderConnections("elevenlabs", true); cerr == nil {
				for _, c := range conns {
					var cd struct {
						APIKey      string `json:"apiKey"`
						AccessToken string `json:"accessToken"`
					}
					if c != nil && c.Data != "" {
						_ = json.Unmarshal([]byte(c.Data), &cd)
					}
					if cd.APIKey != "" {
						apiKey = cd.APIKey
						break
					}
					if cd.AccessToken != "" {
						apiKey = cd.AccessToken
						break
					}
				}
			}
		}
		voices, err = fetchElevenLabsVoices(h.Client, r.Context(), apiKey)
	case "gemini":
		voices = fetchGeminiVoices()
	case "local-device":
		voices = fetchLocalDeviceVoices(r.Context())
	default:
		handlerutil.WriteJSONError(w, http.StatusBadRequest,
			fmt.Sprintf("Provider '%s' does not support voice listing", provider))
		return
	}
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadGateway, err.Error())
		return
	}

	if langFilter != "" {
		filtered := make([]map[string]any, 0, len(voices))
		for _, v := range voices {
			if v["lang"] == langFilter {
				filtered = append(filtered, v)
			}
		}
		voices = filtered
	}

	byLang := map[string]any{}
	for _, v := range voices {
		lang, _ := v["lang"].(string)
		group, ok := byLang[lang].(map[string]any)
		if !ok {
			group = map[string]any{"code": lang, "name": v["langName"], "voices": []map[string]any{}}
			byLang[lang] = group
		}
		group["voices"] = append(group["voices"].([]map[string]any), v)
	}

	languages := make([]map[string]any, 0, len(byLang))
	for _, g := range byLang {
		languages = append(languages, g.(map[string]any))
	}
	sort.Slice(languages, func(i, j int) bool {
		return languages[i]["name"].(string) < languages[j]["name"].(string)
	})

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"voices":    voices,
		"languages": languages,
		"byLang":    byLang,
	})
}

// connectionAPIKey returns the first active connection apiKey/accessToken for
// a provider, mirroring upstream getProviderConnections({provider, isActive}).
func (h *MediaHandler) connectionAPIKey(provider string) string {
	if h.Repo == nil {
		return ""
	}
	conns, err := h.Repo.GetProviderConnections(provider, true)
	if err != nil {
		return ""
	}
	for _, c := range conns {
		var cd struct {
			APIKey      string `json:"apiKey"`
			AccessToken string `json:"accessToken"`
		}
		if c != nil && c.Data != "" {
			_ = json.Unmarshal([]byte(c.Data), &cd)
		}
		if cd.APIKey != "" {
			return cd.APIKey
		}
		if cd.AccessToken != "" {
			return cd.AccessToken
		}
	}
	return ""
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case string:
		var f float64
		_, err := fmt.Sscanf(strings.TrimSpace(n), "%g", &f)
		return f, err == nil
	}
	return 0, false
}
