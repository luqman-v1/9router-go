package web

import (
	"embed"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
)

func init() {
	_ = mime.AddExtensionType(".webmanifest", "application/manifest+json")
}

//go:embed dist/*
var DistFS embed.FS

// Handler returns an http.Handler that serves the embedded SPA files with index.html fallback for client-side routing.
//
// The assets are served pre-compressed. `web/scripts/precompress.ts` writes a
// `.br` and a `.gz` sibling next to every compressible file at build time,
// and this handler picks the best variant the client's Accept-Encoding
// allows. The reason is the deployment this gateway ships into: the dashboard
// is served from the gateway itself, so the bundle crosses the operator's own
// link — often a phone on mobile data — and an uncompressed 1.2 MB script is
// the single largest thing in the first paint.
//
// Compressing at request time was the alternative and was rejected: this
// gateway runs on a 1 vCPU box and already spends its CPU on streaming LLM
// responses, and the bundle never changes between releases, so paying the
// compression cost per request buys nothing the build-time variant did not.
func Handler() http.Handler {
	subFS, err := fs.Sub(DistFS, "dist")
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "Dashboard web assets not available", http.StatusNotFound)
		})
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "" {
			name = "index.html"
		}

		// A file in the embedded FS is served as itself: the CSS, the JS, the
		// SVG, the PNG.
		if isFile(subFS, name) {
			applyAssetHeaders(w, name)
			serveFile(w, r, subFS, name)
			return
		}

		// A path with a file extension that is not in the FS is a missing
		// asset, not a client-side route: answering it with the entry document
		// would hand the browser HTML for a script it asked to execute.
		if strings.Contains(path.Base(name), ".") && !strings.HasSuffix(name, ".html") {
			// Some provider artwork is SVG-only in the embedded FS (e.g. kenari,
			// runcrate, atmorouter, codewhale, hcnsec, keenable, smelt). The
			// frontend requests .png; serve the .svg sibling when no .png exists.
			if strings.HasPrefix(name, "providers/") && strings.HasSuffix(name, ".png") {
				svgName := strings.TrimSuffix(name, ".png") + ".svg"
				if isFile(subFS, svgName) {
					w.Header().Set("Content-Type", "image/svg+xml")
					serveFile(w, r, subFS, svgName)
					return
				}
			}
			http.NotFound(w, r)
			return
		}

		// Everything else is a client-side route, which the SPA resolves on
		// its own. The entry document answers it.
		if !isFile(subFS, "index.html") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		serveFile(w, r, subFS, "index.html")
	})
}

func isFile(subFS fs.FS, name string) bool {
	f, err := subFS.Open(name)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	stat, err := f.Stat()
	if err != nil {
		return false
	}
	return !stat.IsDir()
}

func applyAssetHeaders(w http.ResponseWriter, name string) {
	switch {
	case name == "index.html":
		w.Header().Set("Cache-Control", "no-cache")
	case strings.HasPrefix(name, "assets/"):
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	case name == "sw.js":
		w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Service-Worker-Allowed", "/")
	case name == "manifest.webmanifest":
		w.Header().Set("Content-Type", "application/manifest+json")
	}
}

func serveFile(w http.ResponseWriter, r *http.Request, subFS fs.FS, name string) {
	// The response body depends on the request's Accept-Encoding even when no
	// variant is served: the identity body and the compressed body are
	// different bytes for the same URL. A shared cache that stored one and
	// handed it to a client that asked for the other would break the page,
	// so Vary is set on every path — not only on the compressed one.
	w.Header().Set("Vary", "Accept-Encoding")

	encoding, variant := negotiateEncoding(r.Header.Get("Accept-Encoding"))
	if variant != "" {
		if serveVariant(w, r, subFS, name+variant, name, encoding) {
			return
		}
	}

	// No usable variant: serve the original.
	serveVariant(w, r, subFS, name, name, "")
}

func serveVariant(w http.ResponseWriter, r *http.Request, subFS fs.FS, name, contentName, encoding string) bool {
	f, err := subFS.Open(name)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()

	stat, err := f.Stat()
	if err != nil || stat.IsDir() {
		return false
	}

	if encoding != "" {
		w.Header().Set("Content-Encoding", encoding)
	}
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", contentTypeFor(contentName))
	}

	seeker, ok := f.(io.ReadSeeker)
	if !ok {
		data, readErr := io.ReadAll(f)
		if readErr != nil {
			http.Error(w, "asset unavailable", http.StatusInternalServerError)
			return true
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		// The client can disappear mid-write. The status line and headers are
		// already on the wire by then, so there is nothing left to report and
		// no second response to send — the bytes that did arrive are the ones
		// that count.
		_, _ = w.Write(data)
		return true
	}

	if r.Header.Get("Range") == "" {
		w.Header().Set("Content-Length", strconv.FormatInt(stat.Size(), 10))
	}
	http.ServeContent(w, r, contentName, stat.ModTime(), seeker)
	return true
}

func contentTypeFor(name string) string {
	switch path.Ext(name) {
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".html":
		return "text/html; charset=utf-8"
	case ".json":
		return "application/json"
	case ".webmanifest":
		return "application/manifest+json"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".ico":
		return "image/vnd.microsoft.icon"
	case ".woff2":
		return "font/woff2"
	case ".woff":
		return "font/woff"
	case ".txt":
		return "text/plain; charset=utf-8"
	}
	if t := mime.TypeByExtension(path.Ext(name)); t != "" {
		return t
	}
	return "application/octet-stream"
}

func negotiateEncoding(header string) (encoding string, suffix string) {
	if header == "" {
		return "", ""
	}

	// Preference on a quality tie. Lower is better.
	preference := map[string]int{"br": 0, "gzip": 1}

	bestName := ""
	bestSuffix := ""
	bestQ := -1.0
	bestPreference := 0

	for _, part := range strings.Split(header, ",") {
		fields := strings.Split(strings.TrimSpace(part), ";")
		name := strings.ToLower(strings.TrimSpace(fields[0]))
		rank, supported := preference[name]
		if !supported {
			continue
		}

		q := 1.0
		for _, field := range fields[1:] {
			field = strings.TrimSpace(field)
			if !strings.HasPrefix(strings.ToLower(field), "q=") {
				continue
			}
			parsed, err := strconv.ParseFloat(strings.TrimSpace(field[2:]), 64)
			if err != nil {
				continue
			}
			q = parsed
		}
		// q=0 means "not acceptable", so the variant is never chosen.
		if q <= 0 {
			continue
		}

		if q > bestQ || (q == bestQ && rank < bestPreference) {
			bestName = name
			bestSuffix = nameSuffix(name)
			bestQ = q
			bestPreference = rank
		}
	}

	if bestName == "" {
		return "", ""
	}
	return bestName, bestSuffix
}

func nameSuffix(name string) string {
	if name == "br" {
		return ".br"
	}
	return ".gz"
}
