package media

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/handlerutil"
)

// fetchEdgeTTSVoices returns edge-tts voices (24h in-process cache).
func fetchEdgeTTSVoices(client *http.Client, ctx context.Context) ([]map[string]any, error) {
	voiceCacheMu.Lock()
	if edgeVoiceCache.voices != nil && time.Since(edgeVoiceCache.time) < voicesCacheTTL {
		voices := edgeVoiceCache.voices
		voiceCacheMu.Unlock()
		return voices, nil
	}
	voiceCacheMu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, edgeVoicesURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", edgeUA)
	resp, err := doDirectOrClient(ctx, client, req, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Edge TTS voices fetch failed: %d", resp.StatusCode) //nolint:staticcheck
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	var raw []struct {
		ShortName    string `json:"ShortName"`
		FriendlyName string `json:"FriendlyName"`
		Locale       string `json:"Locale"`
		Gender       string `json:"Gender"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}

	voices := make([]map[string]any, 0, len(raw))
	for _, v := range raw {
		lang, country, _ := strings.Cut(v.Locale, "-")
		name := v.FriendlyName
		if name == "" {
			name = v.ShortName
		}
		name = strings.ReplaceAll(name, "Microsoft ", "")
		// ponytail: faithful to the reference regex, which consumes the "(Natural)"
		// closing paren, yielding e.g. "Aria (English (United States)".
		name = strings.ReplaceAll(name, " Online (Natural) - ", " (")
		voices = append(voices, map[string]any{
			"id":          v.ShortName,
			"name":        name,
			"locale":      v.Locale,
			"lang":        lang,
			"country":     country,
			"countryName": countryName(country, lang),
			"langName":    langName(lang),
			"gender":      v.Gender,
		})
	}

	voiceCacheMu.Lock()
	edgeVoiceCache = voiceCacheEntry{voices: voices, time: time.Now()}
	voiceCacheMu.Unlock()
	return voices, nil
}

// fetchElevenLabsVoices returns elevenlabs voices for apiKey (per-key 24h cache).
func fetchElevenLabsVoices(client *http.Client, ctx context.Context, apiKey string) ([]map[string]any, error) {
	if apiKey == "" {
		return nil, errors.New("ElevenLabs API key required")
	}
	voiceCacheMu.Lock()
	if e, ok := elevenVoiceCache[apiKey]; ok && time.Since(e.time) < voicesCacheTTL {
		voices := e.voices
		voiceCacheMu.Unlock()
		return voices, nil
	}
	voiceCacheMu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, elevenVoicesURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("xi-api-key", apiKey)
	req.Header.Set(constants.HeaderContentType, constants.ContentTypeJSON)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ElevenLabs voices fetch failed: %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	var data struct {
		Voices []map[string]any `json:"voices"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, err
	}

	voices := make([]map[string]any, 0, len(data.Voices))
	for _, v := range data.Voices {
		labels, _ := v["labels"].(map[string]any)
		lang := handlerutil.GetString(labels, "language")
		if lang == "" {
			lang = "en"
		}
		baseLang, _, _ := strings.Cut(lang, "-")
		voice := map[string]any{
			"id":          v["voice_id"],
			"name":        v["name"],
			"locale":      lang,
			"lang":        baseLang,
			"country":     "",
			"countryName": "",
			"langName":    langName(baseLang),
			"gender":      handlerutil.GetString(labels, "gender"),
		}
		if cat, ok := v["category"]; ok {
			voice["category"] = cat
		}
		voices = append(voices, voice)
	}

	voiceCacheMu.Lock()
	elevenVoiceCache[apiKey] = voiceCacheEntry{voices: voices, time: time.Now()}
	voiceCacheMu.Unlock()
	return voices, nil
}

// geminiPrebuilt mirrors the reference's prebuilt list (Gemini has no list API).
var geminiPrebuilt = [][2]string{
	{"Zephyr", "Female"}, {"Puck", "Male"}, {"Charon", "Male"}, {"Kore", "Female"},
	{"Fenrir", "Male"}, {"Leda", "Female"}, {"Orus", "Male"}, {"Aoede", "Female"},
	{"Callirrhoe", "Female"}, {"Autonoe", "Female"}, {"Enceladus", "Male"}, {"Iapetus", "Male"},
	{"Umbriel", "Male"}, {"Algieba", "Male"}, {"Despina", "Female"}, {"Erinome", "Female"},
	{"Algenib", "Male"}, {"Rasalgethi", "Male"}, {"Laomedeia", "Female"}, {"Achernar", "Female"},
	{"Alnilam", "Male"}, {"Schedar", "Male"}, {"Gacrux", "Female"}, {"Pulcherrima", "Female"},
	{"Achird", "Male"}, {"Zubenelgenubi", "Male"}, {"Vindemiatrix", "Female"}, {"Sadachbia", "Male"},
	{"Sadaltager", "Male"}, {"Sulafat", "Female"},
}

func fetchGeminiVoices() []map[string]any {
	voices := make([]map[string]any, 0, len(geminiPrebuilt))
	for _, g := range geminiPrebuilt {
		voices = append(voices, map[string]any{
			"id":          g[0],
			"name":        g[0],
			"locale":      "en",
			"lang":        "en",
			"country":     "",
			"countryName": "",
			"langName":    "English",
			"gender":      g[1],
		})
	}
	return voices
}

var localVoiceLine = regexp.MustCompile(`^([^\s].*?)\s{2,}([a-z]{2}_[A-Z]{2})`)

// fetchLocalDeviceVoices lists voices from the local `say` binary (macOS);
// returns an empty list on any other platform or error, like the reference.
func fetchLocalDeviceVoices(ctx context.Context) []map[string]any {
	voiceCacheMu.Lock()
	if localVoiceCache.voices != nil && time.Since(localVoiceCache.time) < voicesCacheTTL {
		voices := localVoiceCache.voices
		voiceCacheMu.Unlock()
		return voices
	}
	voiceCacheMu.Unlock()

	var voices []map[string]any
	if out, err := exec.CommandContext(ctx, "say", "-v", "?").Output(); err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			m := localVoiceLine.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			name := strings.TrimSpace(m[1])
			locale := m[2]
			lang, country, _ := strings.Cut(locale, "_")
			voices = append(voices, map[string]any{
				"id":          name,
				"name":        name,
				"locale":      strings.ReplaceAll(locale, "_", "-"),
				"lang":        lang,
				"country":     country,
				"countryName": countryName(country, lang),
				"langName":    langName(lang),
				"gender":      "",
			})
		}
	}
	if voices == nil {
		voices = []map[string]any{}
	}

	voiceCacheMu.Lock()
	localVoiceCache = voiceCacheEntry{voices: voices, time: time.Now()}
	voiceCacheMu.Unlock()
	return voices
}
