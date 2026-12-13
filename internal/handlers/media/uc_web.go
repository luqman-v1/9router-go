package media

import (
	"encoding/base64"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// UC web (uncensored.com persona) media provider, ported from upstream
// open-sse/executors/uc-web.js (38a0c449, part of #624): image and video
// generation over the un-metered internal API. The credential is the full
// uncensored.com Cookie header; a short-lived Clerk `__session` JWT is minted
// from the durable `__client` cookie per request, and the account uid comes
// from the minted token's claims.

const (
	ucOrigin       = "https://uncensored.com"
	ucClerkJSVer   = "5.127.1"
	ucPollTimeout  = 300 * time.Second
	ucImageMode    = "dev"
	ucModeration   = "SUPER_LIGHT"
	ucCountry      = "US"
	ucDefaultImage = "seedream-v4.5"
	ucDefaultVideo = "default"
	ucBrowserUA    = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/155.0.0.0 Safari/537.36"
)

// ucImageModel is one image catalog entry; Aspects empty means any ratio,
// Resolutions non-empty pins the `resolution` field.
type ucImageModel struct {
	Name        string
	Upstream    string
	Aspects     []string
	Resolutions []string
}

// ucVideoModel is one video catalog entry; T2V/I2V gate the input image.
type ucVideoModel struct {
	Name        string
	T2V, I2V    bool
	Audio       bool
	Aspects     []string
	Resolutions []string
	Seconds     []int
}

// ucAspectDims maps an aspect ratio to the pixel size /v2/image-gen accepts.
var ucAspectDims = map[string][2]string{
	"1:1":  {"1024", "1024"},
	"16:9": {"1024", "576"},
	"9:16": {"576", "1024"},
	"4:3":  {"1024", "768"},
	"3:4":  {"768", "1024"},
	"3:2":  {"1152", "768"},
	"2:3":  {"768", "1152"},
	"4:5":  {"896", "1120"},
	"5:4":  {"1120", "896"},
	"21:9": {"1344", "576"},
}

// ucImageCatalog mirrors UC_IMAGE_MODELS: ids are the model_version values
// /v2/image-gen accepts.
var ucImageCatalog = map[string]ucImageModel{
	"seedream-v4.5":             {Name: "Seedream v4.5", Aspects: []string{"1:1", "16:9", "9:16", "4:3", "3:4"}},
	"seedream-v5":               {Name: "Seedream v5", Aspects: []string{"1:1", "16:9", "9:16", "4:3", "3:4", "3:2", "2:3"}},
	"seedream-v5-flash":         {Name: "Seedream v5 Flash", Aspects: []string{"1:1", "16:9", "9:16", "4:3", "3:4", "3:2", "2:3", "4:5", "5:4", "21:9"}, Resolutions: []string{"1k", "1.5k", "2k"}},
	"nano-banana-pro-ultra":     {Name: "Nano Banana Pro Ultra", Aspects: []string{"1:1", "3:2", "2:3", "3:4", "4:3", "4:5", "5:4", "9:16", "16:9", "21:9"}, Resolutions: []string{"4k", "8k"}},
	"nano-banana-pro":           {Name: "Nano Banana Pro", Aspects: []string{"1:1", "2:3", "3:2", "3:4", "4:3", "4:5", "5:4", "9:16", "16:9", "21:9"}, Resolutions: []string{"1k", "2k", "4k"}},
	"nano-banana":               {Name: "Nano Banana", Aspects: []string{"1:1", "9:16", "16:9", "3:4", "4:3", "3:2", "2:3", "5:4", "4:5", "21:9"}},
	"nano-banana-2":             {Name: "Nano Banana 2", Aspects: []string{"1:1", "3:2", "2:3", "3:4", "4:3", "4:5", "5:4", "9:16", "16:9", "21:9"}, Resolutions: []string{"1k", "2k", "4k"}},
	"gpt-image":                 {Name: "GPT Image 1.5", Aspects: []string{"1:1", "2:3", "3:2"}},
	"gpt-image-2":               {Name: "GPT Image 2", Aspects: []string{"1:1", "3:2", "2:3", "3:4", "4:3", "4:5", "5:4", "9:16", "16:9", "21:9"}},
	"gpt-image-2.5-flare":       {Name: "GPT Image 2.5 Flare", Aspects: []string{"1:1", "3:2", "2:3", "3:4", "4:3", "4:5", "5:4", "9:16", "16:9", "21:9", "2:1", "1:2", "3:1", "1:3", "9:21"}},
	"gpt-image-2.5-sunburst":    {Name: "GPT Image 2.5 Sunburst", Aspects: []string{"1:1", "3:2", "2:3", "3:4", "4:3", "4:5", "5:4", "9:16", "16:9", "21:9", "2:1", "1:2", "3:1", "1:3", "9:21"}},
	"wan-2.6-image":             {Name: "Wan 2.6", Upstream: "wan-2.6", Aspects: []string{"1:1", "4:3", "3:4", "3:2", "2:3"}},
	"wan-2.7-text-to-image":     {Name: "Wan 2.7", Aspects: []string{"1:1", "16:9", "9:16", "4:3", "3:4", "3:2", "2:3"}},
	"wan-2.7-text-to-image-pro": {Name: "Wan 2.7 Pro", Aspects: []string{"1:1", "16:9", "9:16", "4:3", "3:4", "3:2", "2:3"}},
	"prefect-pony-xl":           {Name: "Prefect Pony XL", Aspects: []string{"1:1", "16:9", "9:16", "4:3", "3:4", "3:2", "2:3"}},
	"1.0":                       {Name: "Flux.1"},
	"1.1":                       {Name: "Flux.1.1"},
	"2.0":                       {Name: "Flux.2"},
	"flux-2-max":                {Name: "Flux 2 Max"},
	"SDXL":                      {Name: "SDXL uncensored"},
	"realism":                   {Name: "Realism"},
	"realism-2":                 {Name: "Realism 2"},
	"z-image-turbo":             {Name: "Z Image Turbo"},
}

// ucVideoCatalog mirrors UC_VIDEO_MODELS: ids are the model values
// /image_to_video accepts.
var ucVideoCatalog = map[string]ucVideoModel{
	"default":                      {Name: "Standard", T2V: true, I2V: true, Aspects: []string{"auto", "16:9", "9:16", "1:1"}, Resolutions: []string{"480p", "720p"}, Seconds: []int{5, 8}},
	"turbo":                        {Name: "Turbo", T2V: true, I2V: true, Aspects: []string{"auto", "16:9", "9:16", "1:1"}, Resolutions: []string{"480p", "720p"}, Seconds: []int{5, 8}},
	"wan-2.2-uncensored-v2":        {Name: "Wan Ultra Uncensored v2", T2V: true, I2V: true, Aspects: []string{"auto", "16:9", "9:16", "1:1"}, Resolutions: []string{"480p", "720p"}, Seconds: []int{5, 8}},
	"wan-2.2-uncensored":           {Name: "Wan Ultra Uncensored", T2V: true, I2V: true, Aspects: []string{"auto", "16:9", "9:16", "1:1"}, Resolutions: []string{"480p", "720p"}, Seconds: []int{5, 8}},
	"wan-2.6":                      {Name: "Wan v2.6", T2V: true, I2V: true, Aspects: []string{"auto", "16:9", "9:16", "1:1"}, Seconds: []int{5, 8}},
	"wan-2.6-ultra":                {Name: "Wan 2.6 Ultra Uncensored", T2V: true, I2V: true},
	"wan-2.7":                      {Name: "Wan 2.7", T2V: true, I2V: true},
	"wan-2.7-pro":                  {Name: "Wan 2.7 Pro", T2V: true, I2V: true},
	"wan-2.7-uncensored":           {Name: "Wan 2.7 Uncensored", T2V: true, I2V: true},
	"wan-2.7-uncensored-v2":        {Name: "Wan 2.7 Uncensored v2", T2V: true, I2V: true},
	"wan-3.0":                      {Name: "Wan 3.0", T2V: true, I2V: true, Audio: true},
	"wan-3.0-uncensored":           {Name: "Wan 3.0 Uncensored", T2V: true, I2V: true, Audio: true},
	"wan-3.0-uncensored-pro":       {Name: "Wan 3.0 Uncensored Pro", T2V: true, I2V: true, Audio: true},
	"sora-2":                       {Name: "Sora 2", T2V: true, I2V: true, Seconds: []int{4, 8, 12}},
	"sora-2-pro":                   {Name: "Sora 2 Pro", T2V: true, I2V: true, Seconds: []int{4, 8, 12}},
	"grok-imagine-video":           {Name: "Grok Imagine Video", T2V: true, I2V: true},
	"bytedance-seedance-2.0":       {Name: "Seedance 2.0", T2V: true, I2V: true},
	"seedance-2.0-fast":            {Name: "Seedance 2.0 Fast", T2V: true, I2V: true},
	"seedance-2.0-uncensored":      {Name: "Seedance 2.0 Uncensored", T2V: true, I2V: true, Audio: true},
	"seedance-2.0-fast-uncensored": {Name: "Seedance 2.0 Fast Uncensored", T2V: true, I2V: true, Audio: true},
	"seedance-2.0-mini-uncensored": {Name: "Seedance 2.0 Mini Uncensored", T2V: true, I2V: true, Audio: true},
	"seedance-2.0-mini-turbo":      {Name: "Seedance 2.0 Mini Turbo Uncensored", T2V: true, I2V: true, Audio: true},
	"seedance-v1.5-pro-uncensored": {Name: "Seedance v1.5 Pro Uncensored", T2V: true, I2V: true, Audio: true},
	"seedance-2.5-uncensored":      {Name: "Seedance 2.5 Uncensored", T2V: true, I2V: true, Audio: true},
	"seedance-2.5":                 {Name: "Seedance 2.5", T2V: true, I2V: true, Audio: true},
	"vidu-q3-uncensored":           {Name: "Vidu Q3 Uncensored", T2V: true, I2V: true},
	"av-gen-v2":                    {Name: "AV-Gen v2 with audio", T2V: true, I2V: true, Audio: true},
	"cosmos-predict":               {Name: "Cosmos Predict 2.5", T2V: true, I2V: true},
	"minimax-h3":                   {Name: "MiniMax H3", T2V: true, I2V: true},
	"happyhorse-1.0":               {Name: "Happy Horse 1.0", T2V: true, I2V: true},
	"wan/v2.2-a14b":                {Name: "Wan v2.2-a14b", T2V: true, I2V: true},
}

// ucMediaError carries the HTTP status the caller must answer with.
type ucMediaError struct {
	status  int
	message string
}

func (e *ucMediaError) Error() string { return e.message }

func ucFail(status int, format string, args ...any) *ucMediaError {
	return &ucMediaError{status: status, message: fmt.Sprintf(format, args...)}
}

// ucCookieJar is a parsed Cookie header.
type ucCookieJar map[string]string

func parseUcCookieJar(header string) ucCookieJar {
	jar := ucCookieJar{}
	for _, part := range strings.Split(header, ";") {
		eq := strings.IndexByte(part, '=')
		if eq < 0 {
			continue
		}
		name := strings.TrimSpace(part[:eq])
		if name != "" {
			jar[name] = strings.TrimSpace(part[eq+1:])
		}
	}
	return jar
}

func (j ucCookieJar) header() string {
	parts := make([]string, 0, len(j))
	for name, value := range j {
		parts = append(parts, name+"="+value)
	}
	return strings.Join(parts, "; ")
}

// ucDecodeJWT reads the payload claims without verifying the signature; the
// token was minted by Clerk this same request (or is the durable client JWT).
func ucDecodeJWT(token string) map[string]any {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		// Some issuers pad; tolerate the standard alphabet too.
		payload, err = base64.URLEncoding.DecodeString(parts[1])
		if err != nil {
			return nil
		}
	}
	var claims map[string]any
	if json.Unmarshal(payload, &claims) != nil {
		return nil
	}
	return claims
}

// The persona endpoints are fixed HTTPS origins in production; they are vars
// so the test suite can aim them at fakes.
var (
	ucHTTPClient   = &http.Client{Timeout: 60 * time.Second}
	ucClerkFAPI    = "https://clerk.uncensored.com"
	ucImageURL     = "https://internal.chatuncensored.ai/v2/image-gen"
	ucVideoURL     = "https://internal.chatuncensored.ai/image_to_video"
	ucSignedURL    = "https://internal-6.pubyar.com/generate-signed-url"
	ucPollInterval = 5 * time.Second
)

// ucSession is a minted Clerk session.
type ucSession struct {
	jwt           string
	uid           string
	rotatedClient string
}

// ucAspectFor resolves the size parameter to an aspect ratio and pixel size,
// honouring the model's allowed ratios (empty = any). A WxH size picks the
// closest allowed ratio; anything unrecognised falls back to the first
// allowed ratio (or 1:1).
func ucAspectFor(size string, allowed []string) map[string]any {
	allowedSet := map[string]bool{}
	for _, a := range allowed {
		allowedSet[a] = true
	}
	isAllowed := func(aspect string) bool {
		if len(allowedSet) == 0 {
			return true
		}
		return allowedSet[aspect]
	}
	pick := func(aspect string) map[string]any {
		dims, ok := ucAspectDims[aspect]
		if !ok || !isAllowed(aspect) {
			return nil
		}
		return map[string]any{
			"aspect_ratio": aspect,
			"imageWidth":   dims[0],
			"imageHeight":  dims[1],
		}
	}
	raw := strings.TrimSpace(size)
	if direct := pick(raw); direct != nil {
		return direct
	}
	if w, h, ok := strings.Cut(raw, "x"); ok {
		width, errW := strconv.ParseFloat(w, 64)
		height, errH := strconv.ParseFloat(h, 64)
		if errW == nil && errH == nil && width > 0 && height > 0 {
			best, bestDelta := "", 1e9
			for aspect, dims := range ucAspectDims {
				if !isAllowed(aspect) {
					continue
				}
				aw, _ := strconv.ParseFloat(dims[0], 64)
				ah, _ := strconv.ParseFloat(dims[1], 64)
				delta := aw/ah - width/height
				if delta < 0 {
					delta = -delta
				}
				if delta < bestDelta {
					bestDelta, best = delta, aspect
				}
			}
			if best != "" {
				return pick(best)
			}
		}
	}
	fallback := "1:1"
	if len(allowed) > 0 {
		fallback = allowed[0]
	}
	if result := pick(fallback); result != nil {
		return result
	}
	return pick("1:1")
}

// upstream resolves the model_version: the explicit override or the catalog
// id the caller looked up.
func (m ucImageModel) upstream(id string) string {
	if m.Upstream != "" {
		return m.Upstream
	}
	return id
}
