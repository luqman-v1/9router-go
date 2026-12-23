package executor

import (
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	json "encoding/json/v2"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/proxy"
)

const (
	geminiWebUploadEndpoint    = "https://content-push.googleapis.com/upload"
	geminiWebUploadFallback    = "https://push.clients6.google.com/upload/"
	geminiWebUploadTenant      = "bard-storage"
	geminiWebUploadDefaultPush = "feeds/mcudyrk2a4khkz"
)

const geminiWebUploadPath = "/upload"

const geminiWebUploadFallbackPath = "/upload/"

const geminiWebMaxImageBytes = 20 << 20

type geminiWebAttachment struct {
	// Path is what content-push returned: an opaque path such as
	// "/contrib_service/ttl_1d/…". The site resolves it server-side.
	Path string
	// Name is the filename the site shows for the attachment.
	Name string
}

func (a geminiWebAttachment) slot() []any {
	return []any{[]string{a.Path}, a.Name}
}

type geminiWebImage struct {
	// Data is the decoded bytes.
	Data []byte
	// MIME is the content type the upload announces.
	MIME string
	// Name is the filename the upload announces.
	Name string
}

type geminiWebImageSource struct {
	// URL is the location of the image: a data URL or an http(s) URL.
	URL string
	// Name is the filename to announce, when the client gave one.
	Name string
}

func geminiWebCollectImages(ctx context.Context, messages []deepSeekMessage, configuredOrigin string) ([]geminiWebImage, error) {
	var images []geminiWebImage
	for _, message := range messages {
		for _, source := range geminiWebImageSources(message.Content) {
			image, err := geminiWebResolveImage(ctx, source, configuredOrigin)
			if err != nil {
				return nil, err
			}
			if image != nil {
				images = append(images, *image)
			}
		}
	}
	return images, nil
}

func geminiWebImageSources(content jsontext.Value) []geminiWebImageSource {
	if len(content) == 0 {
		return nil
	}
	var asString string
	if err := json.Unmarshal(content, &asString); err == nil {
		return nil
	}
	var blocks []map[string]any
	if err := json.Unmarshal(content, &blocks); err != nil {
		return nil
	}
	var sources []geminiWebImageSource
	for _, block := range blocks {
		if source := geminiWebImageSourceOf(block); source != nil {
			sources = append(sources, *source)
		}
	}
	return sources
}

func geminiWebImageSourceOf(block map[string]any) *geminiWebImageSource {
	typ, _ := block["type"].(string)
	switch typ {
	case "image_url":
		url := geminiWebStringOf(block["image_url"])
		if url == "" {
			if object, ok := block["image_url"].(map[string]any); ok {
				url = geminiWebStringOf(object["url"])
			}
		}
		if url == "" {
			return nil
		}
		return &geminiWebImageSource{URL: url}
	case "input_image":
		url := geminiWebStringOf(block["image_url"])
		if url == "" {
			url = geminiWebStringOf(block["url"])
			if url == "" {
				url = geminiWebStringOf(block["file_url"])
			}
		}
		if url == "" {
			return nil
		}
		return &geminiWebImageSource{URL: url}
	case "image":
		source, ok := block["source"].(map[string]any)
		if !ok {
			return nil
		}
		data := geminiWebStringOf(source["data"])
		if data != "" {
			mime := geminiWebStringOf(source["media_type"])
			if mime == "" {
				mime = "image/png"
			}
			return &geminiWebImageSource{URL: "data:" + mime + ";base64," + data}
		}
		url := geminiWebStringOf(source["url"])
		if url == "" {
			return nil
		}
		return &geminiWebImageSource{URL: url}
	}
	return nil
}

func geminiWebStringOf(value any) string {
	text, _ := value.(string)
	return text
}

func geminiWebResolveImage(ctx context.Context, source geminiWebImageSource, configuredOrigin string) (*geminiWebImage, error) {
	raw := strings.TrimSpace(source.URL)
	if raw == "" {
		return nil, nil
	}
	if strings.HasPrefix(raw, "data:") {
		return geminiWebDecodeDataURL(raw, source.Name)
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return nil, geminiWebFailure(http.StatusBadRequest,
			"gemini-web: the image URL could not be read")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, geminiWebFailure(http.StatusBadRequest,
			"gemini-web: only http and https image URLs are supported")
	}
	// The pre-flight answers before the dial, so a refused target costs no
	// connection at all; the strict transport's connect-time guard is the
	// boundary itself, covering the rebind between this lookup and the dial.
	configuredImageOrigin := geminiWebConfiguredImageOrigin(parsed, configuredOrigin)
	if !configuredImageOrigin {
		if err := handlerutil.AssertPublicURL(raw); err != nil {
			return nil, geminiWebFailure(http.StatusForbidden,
				"gemini-web: the image could not be fetched: "+geminiWebSSRFRefusal)
		}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, geminiWebFailure(http.StatusBadRequest,
			"gemini-web: the image URL could not be read: "+err.Error())
	}
	request.Header.Set("User-Agent", geminiWebRemoteImageUserAgent)
	request.Header.Set("Accept", "image/avif,image/webp,image/apng,image/*,*/*;q=0.8")
	response, err := geminiWebImageClientFor(configuredImageOrigin).Do(request)
	if err != nil {
		return nil, geminiWebFailure(http.StatusBadGateway,
			"gemini-web: the image could not be fetched: "+err.Error())
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return nil, geminiWebFailure(http.StatusBadGateway,
			fmt.Sprintf("gemini-web: the image URL answered HTTP %d", response.StatusCode))
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, geminiWebMaxImageBytes+1))
	if err != nil {
		return nil, geminiWebFailure(http.StatusBadGateway,
			"gemini-web: the image could not be read: "+err.Error())
	}
	if len(data) > geminiWebMaxImageBytes {
		return nil, geminiWebFailure(http.StatusRequestEntityTooLarge,
			fmt.Sprintf("gemini-web: an image larger than %d bytes is not accepted", geminiWebMaxImageBytes))
	}
	mime := response.Header.Get("Content-Type")
	if mime == "" {
		mime = http.DetectContentType(data)
	}
	return &geminiWebImage{
		Data: data,
		MIME: mime,
		Name: geminiWebImageName(source.Name, mime),
	}, nil
}

const geminiWebRemoteImageUserAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/150.0.0.0 Safari/537.36"

const geminiWebSSRFRefusal = "private address blocked by SSRF protection"

const geminiWebImageRedirectLimit = 10

func geminiWebImageRedirectGuard(req *http.Request, via []*http.Request) error {
	if len(via) >= geminiWebImageRedirectLimit {
		return fmt.Errorf("stopped after %d redirects", geminiWebImageRedirectLimit)
	}
	if err := handlerutil.AssertPublicURL(req.URL.String()); err != nil {
		return fmt.Errorf("redirect refused: %s: %w", req.URL.Redacted(), err)
	}
	return nil
}

func geminiWebConfiguredImageOrigin(parsed *url.URL, configuredOrigin string) bool {
	if parsed == nil || configuredOrigin == "" {
		return false
	}
	return parsed.Scheme+"://"+parsed.Host == strings.TrimRight(configuredOrigin, "/")
}

func geminiWebImageClientFor(configuredOrigin bool) *http.Client {
	if configuredOrigin {
		return geminiWebConfiguredImageClient()
	}
	return geminiWebImageClient()
}

var geminiWebImageClient = sync.OnceValue(func() *http.Client {
	return newGeminiWebImageClient(proxy.NewStrictSafeTransport())
})

var geminiWebConfiguredImageClient = sync.OnceValue(func() *http.Client {
	return newGeminiWebImageClient(proxy.NewSafeTransport())
})

func newGeminiWebImageClient(transport *http.Transport) *http.Client {
	transport.ResponseHeaderTimeout = 15 * time.Second
	return &http.Client{
		Timeout:       20 * time.Second,
		Transport:     transport,
		CheckRedirect: geminiWebImageRedirectGuard,
	}
}

func geminiWebDecodeDataURL(raw, name string) (*geminiWebImage, error) {
	header, payload, found := strings.Cut(raw, ",")
	if !found {
		return nil, geminiWebFailure(http.StatusBadRequest,
			"gemini-web: the inline image is not a valid data URL")
	}
	mime := "image/png"
	if strings.HasPrefix(header, "data:") {
		if declared := strings.TrimSuffix(strings.TrimPrefix(header, "data:"), ";base64"); declared != "" {
			mime = declared
		}
	}
	data, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return nil, geminiWebFailure(http.StatusBadRequest,
			"gemini-web: the inline image is not valid base64")
	}
	if len(data) > geminiWebMaxImageBytes {
		return nil, geminiWebFailure(http.StatusRequestEntityTooLarge,
			fmt.Sprintf("gemini-web: an image larger than %d bytes is not accepted", geminiWebMaxImageBytes))
	}
	return &geminiWebImage{Data: data, MIME: mime, Name: geminiWebImageName(name, mime)}, nil
}

func geminiWebImageName(name, mime string) string {
	if trimmed := strings.TrimSpace(name); trimmed != "" {
		return sanitizedGeminiWebFileName(trimmed)
	}
	extension := ".png"
	switch {
	case strings.Contains(mime, "jpeg"), strings.Contains(mime, "jpg"):
		extension = ".jpg"
	case strings.Contains(mime, "webp"):
		extension = ".webp"
	case strings.Contains(mime, "gif"):
		extension = ".gif"
	}
	return "image" + extension
}

func sanitizedGeminiWebFileName(name string) string {
	return strings.Map(func(r rune) rune {
		if r == '"' || r == '\r' || r == '\n' {
			return '_'
		}
		return r
	}, name)
}

func (s *geminiWebSession) uploadImage(ctx context.Context, image geminiWebImage) (geminiWebAttachment, error) {
	attachment, err := s.uploadMultipart(ctx, image)
	if err == nil {
		return attachment, nil
	}
	primaryErr := err
	attachment, fallbackErr := s.uploadResumable(ctx, image)
	if fallbackErr == nil {
		return attachment, nil
	}
	return geminiWebAttachment{}, geminiWebFailure(http.StatusBadGateway, fmt.Sprintf(
		"gemini-web: the image could not be uploaded (%s; the fallback upload failed too: %s)",
		primaryErr.Error(), fallbackErr.Error()))
}

func (s *geminiWebSession) uploadMultipart(ctx context.Context, image geminiWebImage) (geminiWebAttachment, error) {
	boundary := "----GeminiWebUpload" + geminiWebRequestUUID()
	body := geminiWebMultipartBody(boundary, image)
	headers := map[string]string{
		"content-type":   "multipart/form-data; boundary=" + boundary,
		"origin":         s.endpoints.origin,
		"referer":        s.endpoints.origin + "/",
		"sec-fetch-site": "cross-site",
		"x-tenant-id":    geminiWebUploadTenant,
		"push-id":        s.pushID(),
	}
	response, err := s.do(ctx, http.MethodPost, s.endpoints.upload, strings.NewReader(body), headers["content-type"], headers)
	if err != nil {
		return geminiWebAttachment{}, err
	}
	defer func() { _ = response.Body.Close() }()
	payload, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return geminiWebAttachment{}, fmt.Errorf("gemini-web: read the upload answer: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return geminiWebAttachment{}, fmt.Errorf("gemini-web: the upload answered HTTP %d", response.StatusCode)
	}
	path := strings.TrimSpace(string(payload))
	if !strings.HasPrefix(path, "/") {
		return geminiWebAttachment{}, fmt.Errorf("gemini-web: the upload answer carried no path")
	}
	return geminiWebAttachment{Path: path, Name: image.Name}, nil
}

func geminiWebUploadAttachments(ctx context.Context, session *geminiWebSession, messages []deepSeekMessage) ([]geminiWebAttachment, error) {
	// The session's origin travels with the images: an image served by the
	// configured node is the operator's own host, not a caller-supplied
	// target, and keeps the transport that node has always been dialled with.
	images, err := geminiWebCollectImages(ctx, messages, session.endpoints.origin)
	if err != nil {
		return nil, err
	}
	if len(images) == 0 {
		return nil, nil
	}
	attachments := make([]geminiWebAttachment, 0, len(images))
	for _, image := range images {
		attachment, err := session.uploadImage(ctx, image)
		if err != nil {
			return nil, err
		}
		attachments = append(attachments, attachment)
	}
	return attachments, nil
}

func (s *geminiWebSession) uploadResumable(ctx context.Context, image geminiWebImage) (geminiWebAttachment, error) {
	initHeaders := map[string]string{
		"content-type":                        "application/x-www-form-urlencoded;charset=UTF-8",
		"origin":                              s.endpoints.origin,
		"referer":                             s.endpoints.origin + "/",
		"sec-fetch-site":                      "same-site",
		"x-tenant-id":                         geminiWebUploadTenant,
		"push-id":                             s.pushID(),
		"x-goog-upload-command":               "start",
		"x-goog-upload-protocol":              "resumable",
		"x-goog-upload-header-content-length": fmt.Sprintf("%d", len(image.Data)),
	}
	response, err := s.do(ctx, http.MethodPost, s.endpoints.uploadFallback,
		strings.NewReader("File name: "+image.Name), initHeaders["content-type"], initHeaders)
	if err != nil {
		return geminiWebAttachment{}, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return geminiWebAttachment{}, fmt.Errorf("gemini-web: the resumable upload answered HTTP %d", response.StatusCode)
	}
	uploadURL := response.Header.Get("x-goog-upload-url")
	if uploadURL == "" {
		return geminiWebAttachment{}, fmt.Errorf("gemini-web: the resumable upload returned no target URL")
	}
	putHeaders := map[string]string{
		"content-type":          "application/x-www-form-urlencoded;charset=UTF-8",
		"origin":                s.endpoints.origin,
		"referer":               s.endpoints.origin + "/",
		"sec-fetch-site":        "same-site",
		"x-tenant-id":           geminiWebUploadTenant,
		"push-id":               s.pushID(),
		"x-goog-upload-command": "upload, finalize",
		"x-goog-upload-offset":  "0",
	}
	putResponse, err := s.do(ctx, http.MethodPost, uploadURL,
		strings.NewReader(string(image.Data)), putHeaders["content-type"], putHeaders)
	if err != nil {
		return geminiWebAttachment{}, err
	}
	defer func() { _ = putResponse.Body.Close() }()
	payload, err := io.ReadAll(io.LimitReader(putResponse.Body, 1<<20))
	if err != nil {
		return geminiWebAttachment{}, fmt.Errorf("gemini-web: read the upload answer: %w", err)
	}
	if putResponse.StatusCode != http.StatusOK {
		return geminiWebAttachment{}, fmt.Errorf("gemini-web: the resumable upload answered HTTP %d", putResponse.StatusCode)
	}
	path := strings.TrimSpace(string(payload))
	if !strings.HasPrefix(path, "/") {
		return geminiWebAttachment{}, fmt.Errorf("gemini-web: the upload answer carried no path")
	}
	return geminiWebAttachment{Path: path, Name: image.Name}, nil
}

func geminiWebMultipartBody(boundary string, image geminiWebImage) string {
	var b strings.Builder
	b.WriteString("--" + boundary + "\r\n")
	b.WriteString("Content-Disposition: form-data; name=\"file\"; filename=\"" + image.Name + "\"\r\n")
	b.WriteString("Content-Type: " + image.MIME + "\r\n\r\n")
	b.Write(image.Data)
	b.WriteString("\r\n--" + boundary + "--\r\n")
	return b.String()
}

func (s *geminiWebSession) pushID() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.page.pushID != "" {
		return s.page.pushID
	}
	return geminiWebUploadDefaultPush
}
