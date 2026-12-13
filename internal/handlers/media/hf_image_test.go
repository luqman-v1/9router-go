package media

import (
	"database/sql"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/providers"
)

// seedHFConn registers one huggingface connection with the fake router as its
// provider image URL (the provider config, not a connection base URL — a
// connection base URL marks a self-hosted endpoint, which keeps the legacy
// payload).
func seedHFConn(t *testing.T, database *sql.DB, routerURL string) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"apiKey": "hf-test"})
	if err != nil {
		t.Fatalf("marshal connection data: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-hf', 'huggingface', 'apikey', 'HuggingFace', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, string(data)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	override := providers.KnownProviders["huggingface"]
	override.ImageURL = routerURL
	providers.KnownProviders["huggingface"] = override
	t.Cleanup(func() {
		original := providers.KnownProviders["huggingface"]
		original.ImageURL = "https://router.huggingface.co"
		providers.KnownProviders["huggingface"] = original
	})
}

// newHFRouter answers with the fal JSON shape (images[].url as a data URI) and
// records the request it received.
func newHFRouter(t *testing.T, reply string) (*httptest.Server, *struct {
	path string
	body map[string]any
	auth string
}) {
	t.Helper()
	seen := &struct {
		path string
		body map[string]any
		auth string
	}{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &seen.body)
		seen.path = r.URL.Path
		seen.auth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(reply))
	}))
	t.Cleanup(server.Close)
	return server, seen
}

func hfImagePOST(t *testing.T, handler *MediaHandler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.HandleImages(rec, req)
	return rec
}

// The router path and the fal payload: the model id resolves to its
// provider-resolved path, the body is fal's own JSON, and the reply's
// images[].url is answered as b64_json in the OpenAI shape (upstream
// decolua/9router#3155c4da).
func TestHandleImages_HuggingFace_FalWire(t *testing.T) {
	const reply = `{"images":[{"url":"data:image/jpeg;base64,QUJD"}]}`
	server, seen := newHFRouter(t, reply)
	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	seedHFConn(t, database, server.URL)
	handler := newTestMediaHandler(repo)

	rec := hfImagePOST(t, handler, `{"model":"hf/black-forest-labs/FLUX.1-dev","prompt":"a red fox","n":2,"size":"1024x768"}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if want := "/fal-ai/fal-ai/flux/dev"; seen.path != want {
		t.Errorf("path = %q, want %q", seen.path, want)
	}
	if seen.body["prompt"] != "a red fox" {
		t.Errorf("prompt = %v, want a red fox", seen.body["prompt"])
	}
	if seen.body["sync_mode"] != true {
		t.Errorf("sync_mode = %v, want true", seen.body["sync_mode"])
	}
	if seen.body["num_images"] != float64(2) {
		t.Errorf("num_images = %v, want 2", seen.body["num_images"])
	}
	size, _ := seen.body["image_size"].(map[string]any)
	if size == nil || size["width"] != float64(1024) || size["height"] != float64(768) {
		t.Errorf("image_size = %v, want {width:1024,height:768}", seen.body["image_size"])
	}
	if _, present := seen.body["inputs"]; present {
		t.Errorf("the legacy {inputs} payload must not reach a fal path: %v", seen.body)
	}
	var served map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &served); err != nil {
		t.Fatalf("parse response: %v", err)
	}
	data, _ := served["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("expected one image, got %v", served["data"])
	}
	if got := data[0].(map[string]any)["b64_json"]; got != "QUJD" {
		t.Errorf("b64_json = %v, want QUJD", got)
	}
}

// A text-to-image model sends no source-image field at all.
func TestHandleImages_HuggingFace_TextToImageHasNoImageField(t *testing.T) {
	server, seen := newHFRouter(t, `{"images":[{"url":"data:image/png;base64,QUJD"}]}`)
	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	seedHFConn(t, database, server.URL)
	handler := newTestMediaHandler(repo)

	rec := hfImagePOST(t, handler, `{"model":"hf/Qwen/Qwen-Image","prompt":"a cat"}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	for _, field := range []string{"image_url", "image_urls", "inputs"} {
		if _, present := seen.body[field]; present {
			t.Errorf("%s present on a text-to-image request: %v", field, seen.body)
		}
	}
}

// FLUX.1 Kontext takes its source image as a single image_url; the other edit
// models take the image_urls array.
func TestHandleImages_HuggingFace_EditImageFields(t *testing.T) {
	for _, tc := range []struct {
		model string
		path  string
		field string
	}{
		{"hf/black-forest-labs/FLUX.1-Kontext-dev", "/fal-ai/fal-ai/flux-kontext/dev", "image_url"},
		{"hf/Qwen/Qwen-Image-Edit", "/fal-ai/fal-ai/qwen-image-edit", "image_urls"},
	} {
		t.Run(tc.model, func(t *testing.T) {
			server, seen := newHFRouter(t, `{"images":[{"url":"data:image/png;base64,QUJD"}]}`)
			database, cleanup := setupMultimodalTestDB(t)
			defer cleanup()
			repo := db.NewRepo(database)
			seedHFConn(t, database, server.URL)
			handler := newTestMediaHandler(repo)

			rec := hfImagePOST(t, handler, `{"model":"`+tc.model+`","prompt":"make it blue","image":"https://example.com/src.png"}`)

			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
			}
			if seen.path != tc.path {
				t.Errorf("path = %q, want %q", seen.path, tc.path)
			}
			if tc.field == "image_url" {
				if got := seen.body["image_url"]; got != "https://example.com/src.png" {
					t.Errorf("image_url = %v, want the source URL", got)
				}
				if _, present := seen.body["image_urls"]; present {
					t.Errorf("image_urls must not accompany image_url: %v", seen.body)
				}
			} else {
				urls, _ := seen.body["image_urls"].([]any)
				if len(urls) != 1 || urls[0] != "https://example.com/src.png" {
					t.Errorf("image_urls = %v, want the source URL", seen.body["image_urls"])
				}
			}
			if _, present := seen.body["inputs"]; present {
				t.Errorf("a mapped edit model must not send the legacy inputs payload: %v", seen.body)
			}
		})
	}
}

// A bare base64 source becomes a data URI — fal does not take raw base64.
func TestHandleImages_HuggingFace_BareBase64BecomesDataURI(t *testing.T) {
	server, seen := newHFRouter(t, `{"images":[{"url":"data:image/png;base64,QUJD"}]}`)
	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	seedHFConn(t, database, server.URL)
	handler := newTestMediaHandler(repo)

	rec := hfImagePOST(t, handler, `{"model":"hf/Qwen/Qwen-Image-Edit","prompt":"make it blue","image":"c3JjLWJ5dGVz"}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	urls, _ := seen.body["image_urls"].([]any)
	if len(urls) != 1 || urls[0] != "data:image/png;base64,c3JjLWJ5dGVz" {
		t.Errorf("image_urls = %v, want the wrapped data URI", seen.body["image_urls"])
	}
}

// A provider image URL (not a data URI) is downloaded by the gateway and
// answered as b64_json.
func TestHandleImages_HuggingFace_FetchesProviderImageURL(t *testing.T) {
	imageServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte{0x89, 0x50, 0x4e, 0x47})
	}))
	defer imageServer.Close()
	routerServer, _ := newHFRouter(t, `{"images":[{"url":"`+imageServer.URL+`/img.png"}]}`)
	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	seedHFConn(t, database, routerServer.URL)
	handler := newTestMediaHandler(repo)

	rec := hfImagePOST(t, handler, `{"model":"hf/Qwen/Qwen-Image","prompt":"a cat"}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "b64_json") {
		t.Fatalf("no b64_json in response: %s", rec.Body.String())
	}
	var served map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &served)
	data, _ := served["data"].([]any)
	got := data[0].(map[string]any)["b64_json"]
	if got != "iVBORw==" {
		t.Errorf("b64_json = %v, want the fetched PNG bytes", got)
	}
}

// An unmapped model is not this lane's: it falls through to the generic
// forwarder (the lane only claims mapped router models).
func TestIsHFImageModel(t *testing.T) {
	for _, tc := range []struct {
		provider, model string
		want            bool
	}{
		{"huggingface", "black-forest-labs/FLUX.1-dev", true},
		{"hf", "Qwen/Qwen-Image", true},
		{"hf", "stabilityai/sd-3.5-not-mapped", false},
		{"openai", "black-forest-labs/FLUX.1-dev", false},
	} {
		got := isHFImageModel(&chat.ModelInfo{Provider: tc.provider, Model: tc.model})
		if got != tc.want {
			t.Errorf("isHFImageModel(%s/%s) = %v, want %v", tc.provider, tc.model, got, tc.want)
		}
	}
}

// A self-hosted endpoint (the connection's own base URL) keeps the legacy
// Inference API payload and answers raw image bytes — that path must not
// change (upstream ca0a1345 keeps it too).
func TestHandleImages_HuggingFace_SelfHostedKeepsLegacyPayload(t *testing.T) {
	var seenBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &seenBody)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte{0x89, 0x50, 0x4e, 0x47})
	}))
	defer server.Close()

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	data, _ := json.Marshal(map[string]any{"apiKey": "hf-test", "baseUrl": server.URL})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-hf-self', 'huggingface', 'apikey', 'Self-hosted', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, string(data)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	handler := newTestMediaHandler(repo)

	rec := hfImagePOST(t, handler, `{"model":"hf/black-forest-labs/FLUX.1-Kontext-dev","prompt":"a fox","image":"c3JjLWJ5dGVz"}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if seenBody["inputs"] != "c3JjLWJ5dGVz" {
		t.Errorf("legacy inputs = %v, want the raw base64 source", seenBody["inputs"])
	}
	params, _ := seenBody["parameters"].(map[string]any)
	if params == nil || params["prompt"] != "a fox" {
		t.Errorf("legacy parameters = %v, want the prompt under parameters", seenBody["parameters"])
	}
	if _, present := seenBody["sync_mode"]; present {
		t.Errorf("a self-hosted endpoint must not receive the fal payload: %v", seenBody)
	}
	if !strings.Contains(rec.Body.String(), "b64_json") {
		t.Errorf("raw image bytes must still be answered in the OpenAI shape: %s", rec.Body.String())
	}
}
