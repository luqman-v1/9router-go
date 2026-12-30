package dashboard

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"9router/proxy/internal/config"
	"9router/proxy/internal/handlerutil"
)

const (
	// logoUploadField is the multipart field name the dashboard posts.
	logoUploadField = "file"
	// logoMaxBytes caps the stored asset. A logo is a small image; anything
	// near this size is not a logo, and an unbounded write into the operator's
	// data dir is what the cap exists to prevent.
	logoMaxBytes = 2 << 20
	// logoMaxRequestBytes bounds the total multipart request body so an
	// oversized upload fails before spilling tens of megabytes to temp files.
	logoMaxRequestBytes = logoMaxBytes + (256 << 10)
	// logoUploadMemory is the in-memory portion ParseMultipartForm buffers
	// before spilling to disk. The logo itself is far smaller; this only
	// bounds the form scaffolding.
	logoUploadMemory = 1 << 20
	// uploadsDirName is the subdirectory of DATA_DIR holding operator-supplied
	// dashboard assets.
	uploadsDirName = "uploads"
)

var logoExtensions = map[string]string{
	".png":  "image/png",
	".svg":  "image/svg+xml",
	".webp": "image/webp",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
}

func logoDir() (string, error) {
	dir := filepath.Join(config.ResolveDataDir(), uploadsDirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return dir, nil
}

func logoFileName(ext string) string {
	return "logo" + ext
}

func (h *DashboardHandler) HandleUploadLogo(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.Repo == nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "settings repository unavailable")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, logoMaxRequestBytes)
	if err := r.ParseMultipartForm(logoUploadMemory); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to parse multipart form: "+err.Error())
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	file, header, err := r.FormFile(logoUploadField)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing '"+logoUploadField+"' field in multipart form")
		return
	}
	defer func() { _ = file.Close() }()

	ext := strings.ToLower(filepath.Ext(header.Filename))
	mediaType, ok := logoExtensions[ext]
	if !ok {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "logo must be a PNG, SVG, WebP or JPEG image")
		return
	}
	if header.Size > logoMaxBytes {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "logo must be 2 MB or smaller")
		return
	}

	dir, err := logoDir()
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to prepare the upload directory: "+err.Error())
		return
	}

	// Stage in a temporary file and persist the settings update before replacing
	// the live asset so a failed write or DB error leaves the existing logo intact.
	limited := io.LimitReader(file, logoMaxBytes+1)
	tmp, err := os.CreateTemp(dir, ".logo-upload-*")
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to create the logo file: "+err.Error())
		return
	}
	tmpName := tmp.Name()
	written, copyErr := func() (int64, error) {
		defer func() { _ = tmp.Close() }()
		return io.Copy(tmp, limited)
	}()
	if copyErr != nil {
		_ = os.Remove(tmpName)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to write the logo file: "+copyErr.Error())
		return
	}
	if written > logoMaxBytes {
		_ = os.Remove(tmpName)
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "logo must be 2 MB or smaller")
		return
	}

	logoURL := "/" + uploadsDirName + "/" + logoFileName(ext)
	updates := map[string]any{appLogoUrlSettingKey: logoURL}
	if err := h.Repo.UpdateSettingsRaw(updates); err != nil {
		_ = os.Remove(tmpName)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to save the logo setting: "+err.Error())
		return
	}
	if err := os.Rename(tmpName, filepath.Join(dir, logoFileName(ext))); err != nil {
		_ = os.Remove(tmpName)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to finalize the logo file: "+err.Error())
		return
	}
	for staleExt := range logoExtensions {
		if staleExt == ext {
			continue
		}
		_ = os.Remove(filepath.Join(dir, logoFileName(staleExt)))
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"status":     "ok",
		"appLogoUrl": logoURL,
		"mediaType":  mediaType,
		"bytes":      written,
	})
}

func logoClearedByUpdate(h *DashboardHandler, updates map[string]any) (string, bool) {
	value, ok := updates[appLogoUrlSettingKey]
	if !ok {
		return "", false
	}
	logo, _ := value.(string)
	if strings.TrimSpace(logo) != "" {
		return "", false
	}
	raw, err := h.Repo.GetSettingsRaw()
	if err != nil || raw == nil {
		return "", false
	}
	previous, _ := raw[appLogoUrlSettingKey].(string)
	if !isUploadedLogoPath(previous) {
		return "", false
	}
	return previous, true
}

func isUploadedLogoPath(value string) bool {
	return strings.HasPrefix(value, "/"+uploadsDirName+"/")
}

func removeUploadedLogo(logoURL string) {
	if !isUploadedLogoPath(logoURL) {
		return
	}
	ext := strings.ToLower(filepath.Ext(logoURL))
	if _, ok := logoExtensions[ext]; !ok {
		return
	}
	dir, err := logoDir()
	if err != nil {
		return
	}
	_ = os.Remove(filepath.Join(dir, logoFileName(ext)))
}

func (h *DashboardHandler) HandleServeUploads(w http.ResponseWriter, r *http.Request) {
	if strings.Contains(r.URL.Path, "..") {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "not found")
		return
	}
	ext := strings.ToLower(filepath.Ext(r.URL.Path))
	mediaType, ok := logoExtensions[ext]
	if !ok {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "not found")
		return
	}
	name := logoFileName(ext)
	if filepath.Base(r.URL.Path) != name {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "not found")
		return
	}

	dir, err := logoDir()
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	f, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			handlerutil.WriteJSONError(w, http.StatusNotFound, "not found")
			return
		}
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = f.Close() }()

	stat, err := f.Stat()
	if err != nil || stat.IsDir() {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "not found")
		return
	}

	w.Header().Set("Content-Type", mediaType)
	// The logo is replaced in place under a name that never changes, so a
	// cached copy would outlive the asset it was fetched for. A short
	// must-revalidate keeps the sidebar's logo honest without forcing a
	// re-fetch on every navigation.
	w.Header().Set("Cache-Control", "public, max-age=0, must-revalidate")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if mediaType == "image/svg+xml" {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	}
	http.ServeContent(w, r, name, stat.ModTime(), f)
}
